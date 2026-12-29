package records

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

var ErrTrialResetActive = errors.New("trial runtime has been admitted")

type TrialResetInstance struct {
	ID, UserID int
	Runtime    string
}

type TrialResetTeam struct {
	ID, UserID int
}

// ResetTrialLite clears the restored rows with foreign keys and transactions
// enabled. Keep the rows until cleanup succeeds so a retry still knows which
// instance workspaces and team resources belong to the trial.
func ResetTrialLite(ctx context.Context, writer *sql.DB, target DrillTarget, cleanup func([]TrialResetInstance, []TrialResetTeam) error) error {
	if writer == nil || cleanup == nil || !strings.HasPrefix(target.Database, "cm_drill_trial_") {
		return ErrIsolation
	}
	conn, err := writer.Conn(ctx)
	if err != nil {
		return ErrDatabase
	}
	defer conn.Close()
	if err := target.check(ctx, conn); err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return ErrDatabase
	}
	defer tx.Rollback()
	if err := checkDrillExecutableSchema(ctx, tx); err != nil {
		return err
	}
	var admitted bool
	if tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM trial_runtime_admission)").Scan(&admitted) != nil {
		return ErrDatabase
	}
	if admitted {
		return ErrTrialResetActive
	}
	catalog, err := Catalog(ctx, tx)
	if err != nil {
		return err
	}
	var externalFK bool
	if tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.KEY_COLUMN_USAGE
		WHERE REFERENCED_TABLE_SCHEMA IS NOT NULL AND
		((TABLE_SCHEMA = DATABASE() AND REFERENCED_TABLE_SCHEMA <> DATABASE()) OR
		(TABLE_SCHEMA <> DATABASE() AND REFERENCED_TABLE_SCHEMA = DATABASE())))`).Scan(&externalFK) != nil {
		return ErrDatabase
	}
	if externalFK {
		return ErrIsolation
	}
	tables := make([]Table, 0, len(catalog))
	knownRows := map[string][32]byte{"instance_lifecycle_scheduler": {}}
	for _, table := range catalog {
		if table.Name != "trial_restore_checks" && trialColumns[table.Name] == "" && trialTeamColumns[table.Name] == "" && !isTrialCatalogTable(table.Name) {
			continue
		}
		if table.Engine != "InnoDB" {
			return ErrSchema
		}
		tables = append(tables, table)
		knownRows[table.Name] = [32]byte{}
	}
	content := TrialCatalogContent{}
	if err := checkBlankWithSeeds(ctx, tx, catalog, knownRows, content); err != nil {
		return err
	}
	ordered, err := sortedTables(tables)
	if err != nil {
		return err
	}
	instances, teams, err := trialResetOwners(ctx, tx)
	if err != nil {
		return err
	}
	for _, table := range slices.Backward(ordered) {
		name, err := quoted(table.Name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+name); err != nil {
			return ErrDatabase
		}
	}
	// The scheduler's inert migration seed may remain. The restored catalog
	// defaults are cleared alongside the other data from the previous package.
	seeds, err := captureTrialSeeds(ctx, tx, catalog, false, content)
	if err != nil {
		return err
	}
	if err := checkBlankWithSeeds(ctx, tx, catalog, seeds, content); err != nil {
		return err
	}
	if err := cleanup(instances, teams); err != nil {
		return err
	}
	if tx.Commit() != nil {
		return ErrDatabase
	}
	return nil
}

func trialResetOwners(ctx context.Context, tx *sql.Tx) ([]TrialResetInstance, []TrialResetTeam, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id, user_id, type, instance_mode, status, owner FROM instances")
	if err != nil {
		return nil, nil, ErrDatabase
	}
	defer rows.Close()
	var instances []TrialResetInstance
	for rows.Next() {
		var instance TrialResetInstance
		var mode, status string
		var owner sql.NullString
		if rows.Scan(&instance.ID, &instance.UserID, &instance.Runtime, &mode, &status, &owner) != nil {
			return nil, nil, ErrDatabase
		}
		if instance.ID <= 0 || instance.UserID <= 0 || mode != "lite" || owner.Valid || status != "stopped" {
			return nil, nil, ErrTrialResetActive
		}
		instances = append(instances, instance)
	}
	if rows.Err() != nil {
		return nil, nil, ErrDatabase
	}
	rows, err = tx.QueryContext(ctx, "SELECT id, user_id, resource_scope, owner FROM teams")
	if err != nil {
		return nil, nil, ErrDatabase
	}
	defer rows.Close()
	var teams []TrialResetTeam
	for rows.Next() {
		var team TrialResetTeam
		var scope string
		var owner sql.NullString
		if rows.Scan(&team.ID, &team.UserID, &scope, &owner) != nil {
			return nil, nil, ErrDatabase
		}
		if team.ID <= 0 || team.UserID <= 0 || scope != "cm" || owner.Valid {
			return nil, nil, ErrIsolation
		}
		teams = append(teams, team)
	}
	if rows.Err() != nil {
		return nil, nil, ErrDatabase
	}
	return instances, teams, nil
}
