package systembackup

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"
	"time"

	"clawreef/internal/systembackup/team"
)

func TestRegistryCoversEmbeddedTableMigrations(t *testing.T) {
	files, err := filepath.Glob("../db/migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatal("no migrations")
	}
	pattern := regexp.MustCompile("(?i)CREATE\\s+TABLE\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?`?([a-z_][a-z0-9_]*)")
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range pattern.FindAllStringSubmatch(string(raw), -1) {
			if _, ok := Policy(match[1]); !ok {
				t.Errorf("unassigned migration table %s in %s", match[1], file)
			}
		}
	}
	seen := map[string]bool{}
	for _, p := range Registry() {
		if seen[p.Name] {
			t.Fatalf("duplicate owner: %s", p.Name)
		}
		seen[p.Name] = true
		if p.Category == "system_backup" && p.BackupStrategy != "metadata_only" {
			t.Fatal("control payload included")
		}
	}
}
func TestCoverageRejectsUnknownObjectsAndInjection(t *testing.T) {
	c := CheckCoverage([]string{"teams", "new_runnable_jobs"})
	if len(c.Unassigned) != 1 || c.Unassigned[0] != "new_runnable_jobs" {
		t.Fatal(c)
	}
	for _, s := range []string{"teams;DROP TABLE users", "../users", "`users`", ""} {
		if _, err := QuoteIdentifier(s); err == nil {
			t.Fatal("unsafe identifier", s)
		}
	}
	if err := ValidateObjectTypes(map[string]string{"teams": "VIEW"}); err == nil {
		t.Fatal("unregistered view accepted")
	}
	if len(RegistryHash()) != 64 {
		t.Fatal("invalid registry hash")
	}
}

func TestTrialControlTablesAreReferenceOnly(t *testing.T) {
	for name, classification := range map[string]string{"trial_import_checks": "internal", "trial_backup_audit": "internal", "trial_archive_checks": "internal", "trial_backup_history": "secret", "trial_restore_checks": "internal", "trial_backup_schedules": "internal", "trial_backup_retention": "internal"} {
		policy, ok := Policy(name)
		if !ok || policy.Category != "system_backup" || policy.Classification != classification || policy.BackupStrategy != "metadata_only" || policy.RestoreStrategy != "reference_only" {
			t.Errorf("trial records %s must stay local: %+v", name, policy)
		}
	}
}

func TestRuntimeManagementCoordinationIsReferenceOnly(t *testing.T) {
	for name, classification := range map[string]string{
		"runtime_management_operations":     "secret",
		"runtime_management_admission_lock": "internal",
		"runtime_pod_deletion_intents":      "secret",
		"instance_workspace_write_fences":   "secret",
		"team_workspace_write_intents":      "secret",
		"browser_writer_registry":           "secret",
	} {
		policy, ok := Policy(name)
		if !ok || policy.Category != "system_backup" || policy.Classification != classification || policy.BackupStrategy != "metadata_only" || policy.RestoreStrategy != "reference_only" {
			t.Errorf("live runtime coordination %s must not be captured or replayed: %+v", name, policy)
		}
	}
}

func TestRuntimeIdentityReservationsAndShutdownHistoryArePreserved(t *testing.T) {
	for _, tc := range []struct {
		name, category string
		row            team.Row
	}{
		{"llm_runtime_model_aliases", "ai_gateway", team.Row{"alias": team.Value("deleted-model-alias"), "model_id": team.Value("999")}},
		{"llm_runtime_provider_refs", "ai_gateway", team.Row{"provider_id": team.Value("old-provider"), "model_ref": team.Value("old-model"), "model_id": team.Value("999")}},
		{"runtime_shutdown_audits", "instances", team.Row{"instance_id": team.Value("42"), "generation": team.Value("7"), "claim_id": team.Value("historical-claim-hash"), "outcome": team.Value("stopped")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy, ok := Policy(tc.name)
			if !ok || policy.Category != tc.category || policy.Classification != "secret" || policy.BackupStrategy != "mysql_dump" || policy.RestoreStrategy != "normalize" {
				t.Fatalf("durable identity/history excluded from encrypted backup: %+v", policy)
			}
			// Deleted deployments retain reservations; history is diagnostic,
			// not a live cancellation receipt or a runnable stop operation.
			change, err := NormalizeDataRow(SQLTable{Name: tc.name}, tc.row, time.Now().UTC())
			if err != nil || change.Reason != "preserved" || change.Quarantined || !reflect.DeepEqual(change.Before, tc.row) || !reflect.DeepEqual(change.After, tc.row) {
				t.Fatalf("identity/history changed during isolated restore: %+v %v", change, err)
			}
		})
	}
}

func TestBrowserOriginBackupPolicies(t *testing.T) {
	ledger, ok := Policy("browser_origin_ports")
	if !ok || ledger.Category != "instances" || ledger.Classification != "secret" || ledger.BackupStrategy != "mysql_dump" || ledger.RestoreStrategy != "normalize" {
		t.Errorf("permanent origin ledger must survive data-only backup/restore: %+v", ledger)
	}
	preview, ok := Policy("instance_workbench_previews")
	if !ok || preview.Category != "system_backup" || preview.Classification != "secret" || preview.BackupStrategy != "metadata_only" || preview.RestoreStrategy != "reference_only" {
		t.Errorf("live preview grants must never be restored: %+v", preview)
	}
	// Tombstones are business security history even if their original instance
	// no longer exists. Neither normalization nor restore may release the port.
	for _, row := range []team.Row{
		{"port": team.Value("31000"), "instance_id": team.Value("42"), "identity_hash": team.Value("abcdef"), "kind": team.Value("native"), "target": team.Value("opencode")},
		{"port": team.Value("31001"), "instance_id": team.Null(), "identity_hash": team.Null(), "kind": team.Null(), "target": team.Null()},
	} {
		change, err := NormalizeDataRow(SQLTable{Name: "browser_origin_ports"}, row, time.Now().UTC())
		if err != nil || change.Reason != "preserved" || change.Quarantined || !reflect.DeepEqual(change.Before, row) || !reflect.DeepEqual(change.After, row) {
			t.Errorf("origin ledger altered during isolated restore: %+v %v", change, err)
		}
	}
}

func TestRepositoriesDoNotCreateSchema(t *testing.T) {
	files, err := filepath.Glob("../repository/*.go")
	if err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(`(?i)CREATE\s+TABLE\s+IF\s+NOT\s+EXISTS`)
	for _, file := range files {
		if len(file) >= 8 && file[len(file)-8:] == "_test.go" {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if pattern.Match(raw) {
			t.Errorf("runtime repository owns DDL instead of migration: %s", file)
		}
	}
}

func TestWorkspaceObservationHistoryBackupPolicy(t *testing.T) {
	policy, ok := Policy("workspace_dashboard_observations")
	if !ok || policy.Category != "instances" || policy.Classification != "secret" || policy.BackupStrategy != "mysql_dump" || policy.RestoreStrategy != "normalize" {
		t.Fatalf("real observation history must survive encrypted data-only backup: %+v", policy)
	}
	row := team.Row{"user_id": team.Value("7"), "bucket_start": team.Value("2026-11-12 00:00:00"), "observed_at": team.Value("2026-11-12 00:00:01.123456"), "snapshot_json": team.Value(`{"total":2,"running":1,"sleeping":1,"eligible_slots":null}`)}
	change, err := NormalizeDataRow(SQLTable{Name: policy.Name}, row, time.Now().UTC())
	if err != nil || change.Reason != "preserved" || change.Quarantined || !reflect.DeepEqual(change.Before, row) || !reflect.DeepEqual(change.After, row) {
		t.Fatalf("history must be preserved without replaying execution state: %+v %v", change, err)
	}
}
