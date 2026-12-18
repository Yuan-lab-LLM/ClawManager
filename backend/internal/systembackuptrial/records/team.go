package records

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const TeamVersion = "team-rows.v1"

var ErrTeamNotStopped = errors.New("team does not have a completed stop or still has writers")
var ErrTeamArchive = errors.New("team history includes archived rows")
var ErrTeamScope = errors.New("team, account or member is outside the supported scope")
var ErrUnregisteredTeam = errors.New("backup scope includes instances from an unregistered team")

var trialTeamColumns = map[string]string{
	"teams":                  "id user_id name description status communication_mode resource_scope owner shared_mount_path created_at updated_at",
	"team_members":           "id team_id instance_id user_id member_key display_name role description status icon_key runtime_type instance_mode created_at updated_at",
	"team_tasks":             "id team_id target_member_id created_by message_id status workflow_state plan_version ledger_version current_phase_id accepted_completion_id payload_json result_json error_message created_at dispatched_at started_at finished_at updated_at",
	"team_events":            "id event_id completion_id sequence_no team_id member_id task_id message_id event_type payload_json occurred_at created_at",
	"team_work_items":        "id team_id root_task_id work_id owner_member_id title status depends_on_json result_json artifact_refs_json created_at started_at finished_at updated_at assignment_id canonical_work_id phase_id revision required_for_root superseded_by review_required validated_revision review_target_assignment_id review_target_revision",
	"team_workflow_phases":   "id team_id root_task_id phase_id plan_version sequence_no status required_for_root decision_required depends_on_json next_phase_id completion_policy created_at completed_at updated_at",
	"team_runtime_lifecycle": "team_id state desired_state",
}

var trialTeamGuardTables = []string{
	"history_archive_records", "team_event_outbox", "team_workspace_write_intents", "instance_runtime_bindings",
	"instance_model_activity", "instance_model_activity_requests", "gateway_runtime_tasks", "instance_commands",
	"instance_workspace_write_intents",
}

func trialSourceTable(table string) bool {
	return trialColumns[table] != "" || trialTeamColumns[table] != "" || isTrialCatalogTable(table) ||
		slices.Contains(trialTeamGuardTables, table)
}

func TrialTeamSourceTables() []string {
	return slices.Concat(TrialSourceTables(), slices.Sorted(maps.Keys(trialTeamColumns)), trialTeamGuardTables)
}

func trialPrimaryKey(table string) string {
	if table == "team_runtime_lifecycle" {
		return "team_id"
	}
	return "id"
}

type TrialTeamScope struct {
	ID          int64  `json:"team_id"`
	UserID      int64  `json:"user_id"`
	SourceClaim string `json:"source_claim"`
}

const MaxTrialTeams = 1024

func trialTeamIDs(scopes []TrialTeamScope) ([]any, map[string]string, error) {
	if len(scopes) == 0 || len(scopes) > MaxTrialTeams {
		return nil, nil, ErrTeamScope
	}
	ids := make([]any, 0, len(scopes))
	owners := make(map[string]string, len(scopes))
	for _, scope := range scopes {
		id := strconv.FormatInt(scope.ID, 10)
		if scope.ID <= 0 || scope.UserID <= 0 || owners[id] != "" {
			return nil, nil, ErrTeamScope
		}
		ids = append(ids, scope.ID)
		owners[id] = strconv.FormatInt(scope.UserID, 10)
	}
	return ids, owners, nil
}

type TrialTeamProof struct {
	Operation string
	Members   string
	StoppedAt string
}

func CheckTrialTeamSource(ctx context.Context, db *sql.DB, database, uuid string, scope TrialTeamScope) (TrialTeamProof, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return TrialTeamProof{}, ErrDatabase
	}
	defer conn.Close()
	if err := checkSourceGrants(ctx, conn, database, uuid, true, TrialCatalogContent{}); err != nil {
		return TrialTeamProof{}, err
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return TrialTeamProof{}, ErrDatabase
	}
	defer tx.Rollback()
	return trialTeamSourceState(ctx, tx, scope)
}

func trialTeamSourceState(ctx context.Context, q *sql.Tx, scope TrialTeamScope) (TrialTeamProof, error) {
	if scope.ID <= 0 || scope.UserID <= 0 || scope.SourceClaim == "" {
		return TrialTeamProof{}, ErrTeamScope
	}
	var proof TrialTeamProof
	var state string
	var ready bool
	err := q.QueryRowContext(ctx, `SELECT l.operation_id, l.state, COALESCE(l.members_json, JSON_ARRAY()),
		COALESCE(DATE_FORMAT(l.stopped_at, '%Y-%m-%dT%H:%i:%s.%fZ'), ''),
		l.desired_state='stopped' AND l.stopped_at IS NOT NULL AND l.fault_recovery_operation_id=''
		AND l.progress=JSON_LENGTH(l.members_json) AND l.progress>0
		AND l.progress=(SELECT COUNT(*) FROM team_members WHERE team_id=t.id AND status<>'deleted')
		FROM teams t JOIN team_runtime_lifecycle l ON l.team_id=t.id
		WHERE t.id=? AND t.user_id=? AND t.resource_scope='cm' AND t.owner IS NULL
		AND t.status='running' AND BINARY t.shared_pvc_name=?`, scope.ID, scope.UserID, scope.SourceClaim).
		Scan(&proof.Operation, &state, &proof.Members, &proof.StoppedAt, &ready)
	if errors.Is(err, sql.ErrNoRows) {
		return TrialTeamProof{}, ErrTeamScope
	}
	if err != nil {
		return TrialTeamProof{}, ErrDatabase
	}
	if !ready || state != "stopped" || proof.Operation == "" {
		return TrialTeamProof{}, ErrTeamNotStopped
	}
	var busy, archived bool
	err = q.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM team_tasks WHERE team_id=t.id AND status NOT IN ('succeeded','failed','cancelled','skipped','superseded')) OR
		EXISTS(SELECT 1 FROM team_event_outbox WHERE team_id=t.id AND status<>'delivered') OR
		EXISTS(SELECT 1 FROM team_workspace_write_intents WHERE team_id=t.id) OR
		EXISTS(SELECT 1 FROM team_members m
			LEFT JOIN instances i ON i.id=m.instance_id
			LEFT JOIN instance_runtime_bindings b ON b.instance_id=i.id
			LEFT JOIN instance_model_activity a ON a.instance_id=i.id
			WHERE m.team_id=t.id AND m.status<>'deleted' AND
			(i.id IS NULL OR i.status<>'stopped' OR b.instance_id IS NOT NULL
			OR EXISTS(SELECT 1 FROM instance_model_activity_requests r WHERE r.instance_id=i.id AND r.generation=i.runtime_generation AND r.finished_at IS NULL)
			OR EXISTS(SELECT 1 FROM gateway_runtime_tasks r WHERE r.instance_id=i.id AND r.generation=i.runtime_generation AND r.finished=FALSE)
			OR EXISTS(SELECT 1 FROM instance_commands c WHERE c.instance_id=i.id AND c.status IN ('pending','queued','accepted','batch_pending','dispatched','running'))
			OR EXISTS(SELECT 1 FROM instance_workspace_write_intents w WHERE w.instance_id=i.id)
			OR COALESCE(a.stop_operation_id,'')<>'' OR a.start_deadline_at IS NOT NULL
			OR NOT EXISTS(SELECT 1 FROM JSON_TABLE(l.members_json, '$[*]'
				COLUMNS(member_id INT PATH '$.member_id', instance_id INT PATH '$.instance_id', generation INT PATH '$.generation')) stopped
				WHERE stopped.member_id=m.id AND stopped.instance_id=i.id AND stopped.generation=i.runtime_generation))),
		EXISTS(SELECT 1 FROM history_archive_records WHERE team_id=t.id AND kind IN ('team_tasks','team_events'))
		FROM teams t JOIN team_runtime_lifecycle l ON l.team_id=t.id WHERE t.id=?`, scope.ID).Scan(&busy, &archived)
	if err != nil {
		return TrialTeamProof{}, ErrDatabase
	}
	if busy {
		return TrialTeamProof{}, ErrTeamNotStopped
	}
	if archived {
		return TrialTeamProof{}, ErrTeamArchive
	}
	return proof, nil
}

func CaptureTrialTeam(ctx context.Context, db *sql.DB, limits Limits, database, uuid string, scope TrialTeamScope, combined bool, selected *TrialScope, content TrialCatalogContent) (Snapshot, TrialTeamProof, error) {
	snapshot, proofs, err := CaptureTrialTeams(ctx, db, limits, database, uuid, []TrialTeamScope{scope}, combined, selected, content)
	return snapshot, proofs[scope.ID], err
}

func CaptureTrialTeams(ctx context.Context, db *sql.DB, limits Limits, database, uuid string, scopes []TrialTeamScope, combined bool, selected *TrialScope, content TrialCatalogContent) (Snapshot, map[int64]TrialTeamProof, error) {
	return captureTrialTeams(ctx, db, limits, database, uuid, scopes, combined, false, selected, content)
}

func CaptureTrialLiteTeams(ctx context.Context, db *sql.DB, limits Limits, database, uuid string, scopes []TrialTeamScope, selected *TrialScope, content TrialCatalogContent) (Snapshot, map[int64]TrialTeamProof, error) {
	return captureTrialTeams(ctx, db, limits, database, uuid, scopes, true, true, selected, content)
}

func captureTrialTeams(ctx context.Context, db *sql.DB, limits Limits, database, uuid string, scopes []TrialTeamScope, combined, lite bool, selected *TrialScope, content TrialCatalogContent) (Snapshot, map[int64]TrialTeamProof, error) {
	ids, _, err := trialTeamIDs(scopes)
	if err != nil {
		return Snapshot{}, nil, err
	}
	if selected != nil && (!combined || (len(selected.UserIDs)+len(selected.Instances) != 0 &&
		(lite && !selected.ValidLite() || !lite && !selected.Valid()))) {
		return Snapshot{}, nil, ErrTrialScope
	}
	projections := maps.Clone(trialColumns)
	maps.Copy(projections, trialTeamColumns)
	predicates := trialTeamPredicates(scopes, ids, combined, lite, selected)
	if lite {
		instances := predicates["instances"]
		if instances.clause == "" {
			instances.clause = " WHERE instance_mode='lite'"
		} else {
			instances.clause = " WHERE instance_mode='lite' AND (" + strings.TrimPrefix(instances.clause, " WHERE ") + ")"
		}
		predicates["instances"] = instances
	}
	content.apply(projections, predicates)
	proofs := make(map[int64]TrialTeamProof, len(scopes))
	snapshot, err := captureRows(ctx, db, limits, func(conn *sql.Conn) error {
		return checkSourceGrants(ctx, conn, database, uuid, true, content)
	}, func(ctx context.Context, q *sql.Tx, check func() error) ([]Table, error) {
		for _, scope := range scopes {
			observed, err := trialTeamSourceState(ctx, q, scope)
			if err != nil {
				return nil, err
			}
			if prior, ok := proofs[scope.ID]; ok && prior != observed {
				return nil, ErrTeamNotStopped
			}
			proofs[scope.ID] = observed
		}
		if combined {
			if err := checkOtherTeamMembers(ctx, q, ids, selected); err != nil {
				return nil, err
			}
		}
		if lite {
			chosenLite := capturePredicate{clause: "i.instance_mode='lite'"}
			if selected == nil {
				if err := checkUnregisteredTrialTeams(ctx, q, ids); err != nil {
					return nil, err
				}
			} else {
				choice := selected.instancePredicate("i.")
				chosenLite.clause += " AND " + choice.clause
				chosenLite.args = choice.args
			}
			if err := checkTrialLiteStopped(ctx, q, chosenLite); err != nil {
				return nil, err
			}
		}
		return projectedTrialCatalog(ctx, q, check, projections)
	}, predicates)
	if err != nil {
		return Snapshot{}, nil, err
	}
	snapshot.Version = TeamVersion
	members := TrialTeamInstanceIDs(snapshot)
	for _, table := range snapshot.Tables {
		if table.Name == "instances" {
			for _, row := range table.Rows {
				if members[row["id"].String()] {
					row["environment_overrides_json"] = Cell{Null: true}
					row["openclaw_config_snapshot_id"] = Cell{Null: true}
				}
			}
		}
	}
	if selected != nil {
		if err := matchTrialScopeWithDependencies(snapshot, *selected, true, true); err != nil {
			return Snapshot{}, nil, err
		}
	}
	if content.Resources {
		if err := normalizeTrialResourceArchive(snapshot); err != nil {
			return Snapshot{}, nil, err
		}
	}
	if err := normalizeExtendedCatalogArchive(snapshot); err != nil {
		return Snapshot{}, nil, err
	}
	return snapshot, proofs, ValidateTrialTeams(snapshot, scopes, combined)
}

// Complete site backups must account for every live CM team, even when it
// currently has no member instances. A missing registration blocks the package.
func checkUnregisteredTrialTeams(ctx context.Context, q *sql.Tx, ids []any) error {
	query := "SELECT EXISTS(SELECT 1 FROM teams WHERE resource_scope='cm' AND owner IS NULL AND status<>'deleted'"
	if len(ids) != 0 {
		query += " AND id NOT IN " + trialSQLList(len(ids))
	}
	var missing bool
	if err := q.QueryRowContext(ctx, query+")", ids...).Scan(&missing); err != nil {
		return ErrDatabase
	}
	if missing {
		return ErrUnregisteredTeam
	}
	return nil
}

func trialSQLList(size int) string {
	return "(" + strings.Repeat("?,", size-1) + "?)"
}

func checkOtherTeamMembers(ctx context.Context, q *sql.Tx, teamIDs []any, selected *TrialScope) error {
	statement := `SELECT EXISTS(SELECT 1 FROM team_members m JOIN instances i ON i.id=m.instance_id
		WHERE m.team_id NOT IN ` + trialSQLList(len(teamIDs)) + " AND m.status<>'deleted'"
	args := slices.Clone(teamIDs)
	if selected != nil {
		chosen := selected.instancePredicate("i.")
		statement += " AND " + chosen.clause
		args = append(args, chosen.args...)
	}
	var found bool
	if err := q.QueryRowContext(ctx, statement+")", args...).Scan(&found); err != nil {
		return ErrDatabase
	}
	if found {
		return ErrUnregisteredTeam
	}
	return nil
}

func trialTeamPredicates(scopes []TrialTeamScope, ids []any, combined, lite bool, selected *TrialScope) map[string]capturePredicate {
	predicates := make(map[string]capturePredicate)
	teamList := trialSQLList(len(ids))
	for _, table := range []string{"team_members", "team_tasks", "team_events", "team_work_items", "team_workflow_phases", "team_runtime_lifecycle"} {
		predicates[table] = capturePredicate{" WHERE team_id IN " + teamList, ids}
	}
	predicates["teams"] = capturePredicate{" WHERE id IN " + teamList, ids}
	member := "SELECT instance_id FROM team_members WHERE team_id IN " + teamList + " AND status<>'deleted' AND instance_id IS NOT NULL"
	predicates["instances"] = capturePredicate{" WHERE id IN (" + member + ")", ids}
	owners := make([]any, 0, len(scopes))
	for _, scope := range scopes {
		owners = append(owners, scope.UserID)
	}
	ownerList := trialSQLList(len(owners))
	accounts := "SELECT id FROM (SELECT id FROM users WHERE is_active=1 AND role='admin' AND auth_provider IN ('','local') ORDER BY (id IN " + ownerList + ") DESC,id LIMIT 1) admin"
	predicates["users"] = capturePredicate{" WHERE id IN " + ownerList + " OR id IN (" + accounts + ")", slices.Concat(owners, owners)}
	predicates["user_quotas"] = capturePredicate{" WHERE user_id IN " + ownerList + " OR user_id IN (" + accounts + ")", slices.Concat(owners, owners)}
	for _, table := range []string{"openclaw_injection_snapshots", "instance_desired_state", "instance_config_revisions"} {
		predicates[table] = capturePredicate{clause: " WHERE 1=0"}
	}
	if !combined {
		return predicates
	}
	ordinary := capturePredicate{"i.id NOT IN (" + member + ")", slices.Clone(ids)}
	if lite {
		ordinary.clause += " AND i.instance_mode='lite'"
	}
	if selected == nil {
		for _, table := range []string{"users", "user_quotas", "instances"} {
			delete(predicates, table)
		}
	} else {
		base := selected.predicates()
		for _, table := range []string{"users", "user_quotas", "instances"} {
			required := predicates[table]
			chosen := base[table]
			predicates[table] = capturePredicate{
				required.clause + " OR (" + strings.TrimPrefix(chosen.clause, " WHERE ") + ")",
				slices.Concat(required.args, chosen.args),
			}
		}
		chosen := selected.instancePredicate("i.")
		ordinary.clause += " AND " + chosen.clause
		ordinary.args = append(ordinary.args, chosen.args...)
	}
	maps.Copy(predicates, trialStartupPredicates(ordinary))
	return predicates
}

func TrialTeamInstanceIDs(snapshot Snapshot) map[string]bool {
	members := make(map[string]bool)
	for _, table := range snapshot.Tables {
		if table.Name == "team_members" {
			for _, row := range table.Rows {
				if row["status"].String() != "deleted" && !row["instance_id"].Null {
					members[row["instance_id"].String()] = true
				}
			}
			break
		}
	}
	return members
}

func ValidateTrialTeam(snapshot Snapshot, scope TrialTeamScope, combined bool) error {
	return ValidateTrialTeams(snapshot, []TrialTeamScope{scope}, combined)
}

func ValidateTrialTeams(snapshot Snapshot, scopes []TrialTeamScope, combined bool) error {
	_, owners, err := trialTeamIDs(scopes)
	if err != nil {
		return err
	}
	baseCatalog, err := withoutExtendedTrialCatalogs(snapshot)
	if err != nil {
		return err
	}
	snapshot = baseCatalog
	if HasTrialResources(snapshot) {
		base, err := withoutTrialResources(snapshot)
		if err != nil {
			return err
		}
		snapshot = base
	}
	if HasTrialSkillHub(snapshot) {
		base, err := withoutTrialSkillHub(snapshot)
		if err != nil {
			return err
		}
		snapshot = base
	}
	if HasTrialAIGateway(snapshot) {
		base, err := withoutTrialGateway(snapshot)
		if err != nil {
			return err
		}
		snapshot = base
	}
	if snapshot.Version != TeamVersion || len(snapshot.Tables) != len(trialColumns)+len(trialTeamColumns) {
		return ErrSchema
	}
	if err := validateSnapshot(snapshot); err != nil {
		return err
	}
	base := Snapshot{Version: Version}
	index := make(map[string]map[string]Row)
	for _, table := range snapshot.Tables {
		if projection := trialTeamColumns[table.Name]; projection != "" {
			if len(table.PrimaryKey) != 1 || table.PrimaryKey[0] != trialPrimaryKey(table.Name) ||
				len(table.ForeignKeys)+len(table.UniqueKeys) != 0 || len(table.Columns) != len(strings.Fields(projection)) {
				return ErrSchema
			}
			for _, field := range strings.Fields(projection) {
				if !hasColumn(table, field) {
					return ErrSchema
				}
			}
		} else {
			base.Tables = append(base.Tables, table)
		}
		key := trialPrimaryKey(table.Name)
		index[table.Name] = make(map[string]Row)
		for _, row := range table.Rows {
			id := row[key].String()
			if !positiveID(id) {
				return ErrData
			}
			index[table.Name][id] = row
		}
	}
	if err := ValidateTrial(base); err != nil {
		return err
	}
	if len(index["teams"]) != len(owners) || len(index["team_runtime_lifecycle"]) != len(owners) {
		return ErrTeamScope
	}
	ownerAccounts := make(map[string]bool)
	for id, owner := range owners {
		team, user := index["teams"][id], index["users"][owner]
		lifecycle := index["team_runtime_lifecycle"][id]
		if team["resource_scope"].String() != "cm" || !team["owner"].Null || team["status"].String() != "running" ||
			team["shared_mount_path"].String() != "/team" || team["user_id"].String() != owner ||
			user["is_active"].String() != "1" || !slices.Contains([]string{"", "local"}, user["auth_provider"].String()) ||
			lifecycle["state"].String() != "stopped" || lifecycle["desired_state"].String() != "stopped" {
			return ErrTeamScope
		}
		ownerAccounts[owner] = true
	}
	localAdmin := false
	for _, account := range index["users"] {
		local := slices.Contains([]string{"", "local"}, account["auth_provider"].String())
		active := account["is_active"].String() == "1"
		if !combined && (!local || !active) {
			return ErrTeamScope
		}
		localAdmin = localAdmin || (local && active && account["role"].String() == "admin")
	}
	if !localAdmin {
		return ErrTeamScope
	}
	if !combined {
		if len(index["users"]) > len(ownerAccounts)+1 || len(index["openclaw_injection_snapshots"])+len(index["instance_desired_state"])+len(index["instance_config_revisions"]) != 0 {
			return ErrTeamScope
		}
	}
	for name := range trialTeamColumns {
		if name == "teams" {
			continue
		}
		for _, row := range index[name] {
			if owners[row["team_id"].String()] == "" {
				return ErrTeamScope
			}
		}
	}
	bound := make(map[string]bool)
	leaders := make(map[string]int)
	for _, member := range index["team_members"] {
		teamID := member["team_id"].String()
		owner := owners[teamID]
		if member["user_id"].String() != owner {
			return ErrTeamScope
		}
		instanceID := member["instance_id"]
		if member["status"].String() == "deleted" && instanceID.Null {
			continue
		}
		instance := index["instances"][instanceID.String()]
		kind := instance["type"].String()
		if instance["user_id"].String() != owner || !instance["owner"].Null ||
			!instance["environment_overrides_json"].Null || !instance["openclaw_config_snapshot_id"].Null ||
			instance["instance_mode"].String() != "lite" || instance["runtime_type"].String() != "gateway" ||
			member["instance_mode"].String() != "lite" || member["runtime_type"].String() != kind ||
			(kind != "hermes" && kind != "openclaw") || bound[instanceID.String()] ||
			!slices.Contains([]string{"offline", "idle", "busy"}, member["status"].String()) {
			return ErrTeamScope
		}
		bound[instanceID.String()] = true
		if member["role"].String() == "leader" {
			leaders[teamID]++
		}
	}
	for id := range owners {
		if leaders[id] != 1 {
			return ErrTeamScope
		}
	}
	if !combined && len(bound) != len(index["instances"]) {
		return ErrTeamScope
	}
	for _, table := range []string{"instance_desired_state", "instance_config_revisions"} {
		for _, row := range index[table] {
			if bound[row["instance_id"].String()] {
				return ErrTeamScope
			}
		}
	}
	for _, row := range index["team_tasks"] {
		if index["team_members"][row["target_member_id"].String()]["team_id"].String() != row["team_id"].String() ||
			!slices.Contains([]string{"succeeded", "failed", "cancelled", "skipped", "superseded"}, row["status"].String()) {
			return ErrTeamScope
		}
	}
	for name, taskColumn := range map[string]string{"team_events": "task_id", "team_work_items": "root_task_id", "team_workflow_phases": "root_task_id"} {
		for _, row := range index[name] {
			task := row[taskColumn]
			teamID := row["team_id"].String()
			if !task.Null && index["team_tasks"][task.String()]["team_id"].String() != teamID {
				return ErrTeamScope
			}
			for _, field := range []string{"member_id", "owner_member_id"} {
				if ref, ok := row[field]; ok && !ref.Null && index["team_members"][ref.String()]["team_id"].String() != teamID {
					return ErrTeamScope
				}
			}
		}
	}
	return nil
}
