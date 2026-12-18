package records

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
)

func TestTrialTeamRestoreProjection(t *testing.T) {
	snapshot := trialFixture()
	snapshot.Version = TeamVersion
	makeRow := func(table Table, values map[string]string) Row {
		row := make(Row)
		for _, column := range table.Columns {
			row[column.Name] = Cell{Null: true}
			if value, ok := values[column.Name]; ok {
				row[column.Name] = Text(value)
			}
		}
		return row
	}
	for i := range snapshot.Tables {
		table := &snapshot.Tables[i]
		switch table.Name {
		case "instances":
			for _, spec := range []struct{ id, kind string }{{"7", "hermes"}, {"8", "openclaw"}} {
				row := makeRow(*table, map[string]string{
					"id": spec.id, "user_id": "1", "type": spec.kind, "instance_mode": "lite", "runtime_type": "gateway",
				})
				if spec.id == "7" {
					table.Rows = nil
				}
				table.Rows = append(table.Rows, row)
			}
		case "instance_config_revisions", "instance_desired_state", "openclaw_injection_snapshots":
			table.Rows = nil
		}
	}
	values := map[string][]map[string]string{
		"teams": {{"id": "2", "user_id": "1", "name": "Team", "resource_scope": "cm", "status": "running", "shared_mount_path": "/team"}},
		"team_members": {
			{"id": "3", "team_id": "2", "user_id": "1", "instance_id": "7", "role": "leader", "status": "idle", "runtime_type": "hermes", "instance_mode": "lite"},
			{"id": "4", "team_id": "2", "user_id": "1", "instance_id": "8", "role": "member", "status": "offline", "runtime_type": "openclaw", "instance_mode": "lite"},
		},
		"team_tasks":             {{"id": "12", "team_id": "2", "target_member_id": "3", "created_by": "1", "status": "failed"}},
		"team_events":            {{"id": "18", "team_id": "2", "task_id": "12", "member_id": "4", "payload_json": `{"text":"history"}`}},
		"team_work_items":        {{"id": "22", "team_id": "2", "root_task_id": "12", "status": "running"}},
		"team_workflow_phases":   {{"id": "24", "team_id": "2", "root_task_id": "12", "status": "planned"}},
		"team_runtime_lifecycle": {{"team_id": "2", "state": "stopped", "desired_state": "stopped"}},
	}
	for name, projection := range trialTeamColumns {
		table := Table{Name: name, Engine: "InnoDB", PrimaryKey: []string{trialPrimaryKey(name)}}
		for _, column := range strings.Fields(projection) {
			table.Columns = append(table.Columns, Column{Name: column, Type: "varchar(255)", Nullable: true})
		}
		for _, row := range values[name] {
			table.Rows = append(table.Rows, makeRow(table, row))
		}
		snapshot.Tables = append(snapshot.Tables, table)
	}

	scope := TrialTeamScope{ID: 2, UserID: 1, SourceClaim: "team-claim"}
	var encoded bytes.Buffer
	if err := Encode(&encoded, snapshot); err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(&encoded, Limits{MaxRows: 1000, MaxBytes: 1 << 20})
	if err != nil || ValidateTrialTeam(decoded, scope, false) != nil {
		t.Fatalf("Team archive could not be read: %v", err)
	}
	if !errors.Is(ValidateTrial(decoded), ErrSchema) {
		t.Fatal("ordinary instance restoration accepted Team records")
	}

	var target []Table
	extraColumns := map[string][]string{
		"teams": {"redis_url_secret_name", "redis_url_secret_key", "team_token_secret_name", "team_token_secret_key",
			"redis_events_last_id", "shared_pvc_name", "shared_pvc_namespace", "storage_class"},
		"team_members": {"availability", "current_task_id", "runtime_task_id"},
		"team_events":  {"redis_stream_id"},
		"team_tasks":   {"redis_stream_id"},
	}
	for _, table := range decoded.Tables {
		table.Columns = append([]Column(nil), table.Columns...)
		for name := range trialReset[table.Name] {
			table.Columns = append(table.Columns, Column{Name: name, Type: "varchar(255)", Nullable: true})
		}
		for _, name := range extraColumns[table.Name] {
			table.Columns = append(table.Columns, Column{Name: name, Type: "varchar(255)", Nullable: true})
		}
		table.Rows = nil
		target = append(target, table)
	}
	placement := Placement{Namespace: "cm-drill-test", StorageClass: "test-nfs", Team: &TrialTeamPlacement{
		Scope: scope, SharedNamespace: "cm-drill-test", SharedClaim: "restored-workspaces", SharedClass: "test-nfs",
		Secret: "clawreef-team-2-bus", Instances: map[string]TrialTeamInstancePlacement{
			"7": {Workspace: "/workspaces/hermes/user-1/instance-7", Environment: `{"CLAWMANAGER_TEAM_ID":"2"}`},
			"8": {Workspace: "/workspaces/openclaw/user-1/instance-8", Environment: `{"CLAWMANAGER_TEAM_ID":"2"}`},
		},
	}}
	plan, err := normalizeTrial(context.Background(), decoded, target, placement)
	if err != nil {
		t.Fatal(err)
	}
	checks := map[string]map[string]string{
		"instances":              {"status": "stopped", "workspace_path": "/workspaces/hermes/user-1/instance-7"},
		"teams":                  {"redis_events_last_id": "0-0", "shared_pvc_name": "restored-workspaces"},
		"team_events":            {"payload_json": `{"text":"history"}`},
		"team_members":           {"status": "offline"},
		"team_work_items":        {"status": "cancelled"},
		"team_workflow_phases":   {"status": "cancelled"},
		"team_runtime_lifecycle": {"state": "stopped"},
	}
	for _, table := range plan.Data.Tables {
		for field, expected := range checks[table.Name] {
			if got := table.Rows[0][field].String(); got != expected {
				t.Errorf("%s.%s = %q, want %q", table.Name, field, got, expected)
			}
		}
	}
	t.Run("restore standalone records with team", func(t *testing.T) {
		mixed := Snapshot{Version: TeamVersion, Tables: append([]Table(nil), decoded.Tables...)}
		for _, ordinary := range trialFixture().Tables {
			if len(ordinary.Rows) == 0 {
				continue
			}
			row := ordinary.Rows[0]
			switch ordinary.Name {
			case "users":
				row["id"], row["username"] = Text("10"), Text("standalone-owner")
				row["is_active"], row["role"] = Text("0"), Text("user")
			case "instances":
				row["id"], row["user_id"] = Text("9"), Text("10")
			case "openclaw_injection_snapshots":
				row["user_id"] = Text("10")
				fallthrough
			default:
				row["instance_id"] = Text("9")
			}
			for i := range mixed.Tables {
				if mixed.Tables[i].Name == ordinary.Name {
					mixed.Tables[i].Rows = append(append([]Row(nil), mixed.Tables[i].Rows...), row)
				}
			}
		}

		if err := ValidateTrialTeam(mixed, scope, false); !errors.Is(err, ErrTeamScope) {
			t.Fatalf("legacy Team package accepted standalone records: %v", err)
		}
		selection := TrialScope{Instances: []TrialInstanceChoice{{ID: 7, UserID: 1}, {ID: 9, UserID: 10}}}
		if err := matchTrialScopeWithDependencies(mixed, selection, true, true); err != nil {
			t.Fatal(err)
		}
		selection.Instances[0].UserID = 10
		if err := matchTrialScopeWithDependencies(mixed, selection, true, true); !errors.Is(err, ErrTrialScope) {
			t.Fatalf("mixed selection accepted a stale instance owner: %v", err)
		}

		mixedTeam := *placement.Team
		mixedTeam.Combined = true
		mixedPlacement := placement
		mixedPlacement.Team = &mixedTeam
		mixedPlan, err := normalizeTrial(context.Background(), mixed, target, mixedPlacement)
		if err != nil {
			t.Fatal(err)
		}
		if mixedPlan.Users != 2 || mixedPlan.Instances != 3 {
			t.Fatalf("restore planned %d users and %d instances", mixedPlan.Users, mixedPlan.Instances)
		}
		for _, table := range mixedPlan.Data.Tables {
			if table.Name != "instances" {
				continue
			}
			for _, row := range table.Rows {
				switch row["id"].String() {
				case "7":
					if row["workspace_path"].String() != "/workspaces/hermes/user-1/instance-7" {
						t.Fatal("team member lost its target workspace")
					}
				case "9":
					if !row["workspace_path"].Null || row["environment_overrides_json"].String() != `{"STATIC":"value"}` ||
						row["openclaw_config_snapshot_id"].String() != "2" || row["status"].String() != "stopped" {
						t.Fatal("standalone instance received Team placement or lost its startup config")
					}
				}
			}
		}
	})
	t.Run("restore two teams with separate placement", func(t *testing.T) {
		mixed := Snapshot{Version: TeamVersion, Tables: append([]Table(nil), decoded.Tables...)}
		for i := range mixed.Tables {
			table := &mixed.Tables[i]
			switch table.Name {
			case "instances", "teams", "team_members", "team_runtime_lifecycle", "team_tasks", "team_events":
				row := maps.Clone(table.Rows[0])
				for key, value := range map[string]string{
					"id":      map[string]string{"instances": "9", "teams": "5", "team_members": "6", "team_tasks": "13", "team_events": "19"}[table.Name],
					"team_id": "5", "instance_id": "9", "target_member_id": "6", "task_id": "13", "member_id": "6",
				} {
					if _, exists := row[key]; exists {
						row[key] = Text(value)
					}
				}
				table.Rows = append(append([]Row(nil), table.Rows...), row)
			}
		}
		first, second := *placement.Team, *placement.Team
		first.Combined, second.Combined = true, true
		second.Scope = TrialTeamScope{ID: 5, UserID: 1, SourceClaim: "other-team-claim"}
		second.Secret = "clawreef-team-5-bus"
		second.Instances = map[string]TrialTeamInstancePlacement{
			"9": {Workspace: "/workspaces/hermes/user-1/instance-9", Environment: `{"CLAWMANAGER_TEAM_ID":"5"}`},
		}
		destination := placement
		destination.Team, destination.Teams = nil, []*TrialTeamPlacement{&first, &second}
		restored, err := normalizeTrial(context.Background(), mixed, target, destination)
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range restored.Data.Tables {
			switch table.Name {
			case "teams":
				for _, row := range table.Rows {
					want := "clawreef-team-" + row["id"].String() + "-bus"
					if got := row["redis_url_secret_name"].String(); got != want {
						t.Errorf("Team Redis Secret = %q, want %q", got, want)
					}
				}
			case "instances":
				for _, row := range table.Rows {
					if row["id"].String() == "9" && row["environment_overrides_json"].String() != second.Instances["9"].Environment {
						t.Fatal("second team member was not assigned its own runtime")
					}
				}
			}
		}
		first.Instances, second.Instances = second.Instances, first.Instances
		if _, err := normalizeTrial(context.Background(), mixed, target, destination); !errors.Is(err, ErrNormalization) {
			t.Fatalf("cross-team placement was accepted: %v", err)
		}
		for _, table := range mixed.Tables {
			if table.Name == "team_events" {
				table.Rows[1]["task_id"] = Text("12")
			}
		}
		if err := ValidateTrialTeams(mixed, []TrialTeamScope{first.Scope, second.Scope}, true); !errors.Is(err, ErrTeamScope) {
			t.Fatalf("cross-team event reference was accepted: %v", err)
		}
	})
	for _, table := range decoded.Tables {
		if table.Name == "team_members" {
			table.Rows[1]["instance_id"] = Text("7")
			if !errors.Is(ValidateTrialTeam(decoded, scope, false), ErrTeamScope) {
				t.Fatal("Team accepted a mismatched member instance")
			}
		}
	}
}
