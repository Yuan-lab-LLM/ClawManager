package systembackuptrial

import (
	"context"
	"database/sql"
	"errors"

	appdb "clawreef/internal/db"
	domain "clawreef/internal/systembackuptrial/records"
)

var errRestoreMigrations = errors.New("restore target requires offline migration")
var errRestoreMigrationRead = errors.New("restore target migration check unavailable")

// Only targets that switch into the application must match all of its
// migrations. Data-only restores retain their scoped schema checks.
func checkRuntimeMigrations(ctx context.Context, reader *sql.DB, target trialPlacement) error {
	if target.RuntimeActivation == nil {
		return nil
	}
	err := appdb.VerifyEmbeddedMigrations(ctx, reader)
	if errors.Is(err, appdb.ErrOfflineMigration) {
		return errRestoreMigrations
	}
	if err != nil {
		return errRestoreMigrationRead
	}
	return nil
}

// Recheck the independently authenticated target before switching the live
// Deployment, even when the earlier restore passed.
func (s *Service) checkedRestoreReader(ctx context.Context, placement trialPlacement) (*sql.DB, string, error) {
	if s.value("RESTORE_ISOLATED") != "true" {
		return nil, "", domain.ErrIsolation
	}
	reader, name, err := s.database("RESTORE_READ")
	if err != nil {
		return nil, "", err
	}
	target := domain.DrillTarget{Database: name, ServerUUID: s.value("RESTORE_UUID"), CheckIsolation: func(ctx context.Context) error { return ctx.Err() }}
	if err = domain.CheckTrialTargetReader(ctx, reader, target); err == nil {
		err = checkRuntimeMigrations(ctx, reader, placement)
	}
	if err != nil {
		reader.Close()
		return nil, "", err
	}
	return reader, name, nil
}
