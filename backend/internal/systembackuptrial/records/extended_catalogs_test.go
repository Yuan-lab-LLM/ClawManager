package records

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestTrialExtendedCatalogRestore(t *testing.T) {
	snapshot := extendedCatalogFixture(t)
	if err := ValidateTrial(snapshot); err != nil {
		t.Fatal(err)
	}
	target := append([]Table(nil), snapshot.Tables...)
	for i := range target {
		if target[i].Name == "enterprise_auth_settings" {
			target[i].Columns = append(append([]Column(nil), target[i].Columns...),
				Column{Name: "ldap_bind_password_ciphertext", Type: "text", Nullable: true})
		}
	}
	plan, err := normalizeTrial(context.Background(), snapshot, target, Placement{Namespace: "cm-drill-test", StorageClass: "test"})
	if err != nil {
		t.Fatal(err)
	}
	rows := make(map[string]Row)
	for _, table := range plan.Data.Tables {
		if len(table.Rows) != 0 {
			rows[table.Name] = table.Rows[0]
		}
	}
	channel := rows["openclaw_config_resources"]
	if channel["enabled"].String() != "0" || !strings.Contains(channel["content_json"].String(), "channel-one") ||
		strings.Contains(channel["content_json"].String(), "inline-fixture") ||
		rows["openclaw_config_bundle_items"]["resource_id"].String() != "12" ||
		rows["openclaw_config_bundle_skills"]["skill_id"].String() != "20" {
		t.Fatal("configuration was not made editable without retaining its inline credential and active channel")
	}
	ldap := rows["enterprise_auth_settings"]
	if ldap["enabled"].String() != "0" || ldap["allow_local_fallback"].String() != "1" ||
		!ldap["updated_by"].Null || !ldap["ldap_bind_password_ciphertext"].Null {
		t.Fatal("LDAP was not restored as an inactive configuration")
	}
	northbound := rows["northbound_admin_settings"]
	if northbound["api_enabled"].String() != "0" || northbound["external_node_port"].String() != "0" ||
		northbound["owner_teams_enabled"].String() != "0" ||
		rows["northbound_caller_policies"]["enabled"].String() != "0" ||
		rows["northbound_caller_policies"]["scopes_json"].String() != `["query"]` {
		t.Fatal("northbound policy scope or target-side isolation was lost")
	}
	if rows["custom_team_templates"]["name"].String() != "My template" ||
		rows["risk_rules"]["pattern"].String() != "example-policy" {
		t.Fatal("the team template or risk rule was dropped")
	}
}

func TestTrialExtendedCatalogRejectsDanglingDependencies(t *testing.T) {
	for _, tc := range []struct {
		table, column, value string
		want                 error
	}{
		{"openclaw_config_bundle_items", "resource_id", "99", ErrData},
		{"openclaw_config_bundle_skills", "skill_id", "99", ErrTrialScope},
		{"skills", "source_type", "discovered_in_instance", ErrTrialScope},
		{"openclaw_config_resources", "content_json", `{"config":{"token":"bad"}}`, ErrData},
		{"custom_team_templates", "resource_scope", "northbound", ErrData},
	} {
		t.Run(tc.table, func(t *testing.T) {
			snapshot := extendedCatalogFixture(t)
			for _, table := range snapshot.Tables {
				if table.Name == tc.table {
					table.Rows[0][tc.column] = Text(tc.value)
				}
			}
			if err := ValidateTrial(snapshot); !errors.Is(err, tc.want) {
				t.Fatalf("wanted %v, got %v", tc.want, err)
			}
		})
	}
}

func extendedCatalogFixture(t *testing.T) Snapshot {
	t.Helper()
	snapshot := trialFixture()
	snapshot.Tables = append(snapshot.Tables, trialResourceFixture()...)
	rows := map[string]Row{
		"skills":         {"id": Text("20"), "user_id": Text("1"), "visibility": Text("private"), "current_version_id": Text("21"), "source_type": Text("uploaded"), "status": Text("active")},
		"skill_versions": {"id": Text("21"), "skill_id": Text("20"), "blob_id": Text("22")},
		"skill_blobs":    {"id": Text("22"), "scan_status": Text("completed")},
		"openclaw_config_resources": {"id": Text("12"), "user_id": Text("1"), "resource_type": Text("channel"), "enabled": Text("1"),
			"content_json": Text(`{"config":{"accounts":[{"name":"channel-one","appSecret":"inline-fixture"}]}}`)},
		"openclaw_config_bundles":       {"id": Text("13"), "user_id": Text("1"), "name": Text("My bundle")},
		"openclaw_config_bundle_items":  {"id": Text("14"), "bundle_id": Text("13"), "resource_id": Text("12")},
		"openclaw_config_bundle_skills": {"id": Text("15"), "bundle_id": Text("13"), "skill_id": Text("20")},
		"custom_team_templates":         {"id": Text("16"), "user_id": Text("1"), "resource_scope": Text("cm"), "spec_json": Text(`{"roles":[]}`), "name": Text("My template")},
		"enterprise_auth_settings":      {"id": Text("17"), "enabled": Text("1"), "updated_by": Text("99"), "provider": Text("ldap")},
		"northbound_admin_settings":     {"id": Text("1"), "api_enabled": Text("1"), "external_node_port": Text("32443"), "owner_teams_enabled": Text("1")},
		"northbound_caller_policies":    {"user_id": Text("1"), "enabled": Text("1"), "scopes_json": Text(`["query"]`)},
		"risk_rules":                    {"id": Text("18"), "pattern": Text("example-policy")},
	}
	for _, projection := range []map[string]string{trialOpenClawColumns, trialSiteColumns, trialSkillHubColumns} {
		for name, fields := range projection {
			table := Table{Name: name, Engine: "InnoDB", PrimaryKey: trialPrimaryKeys(name)}
			fixture, exists := rows[name]
			for _, field := range strings.Fields(fields) {
				table.Columns = append(table.Columns, Column{Name: field, Type: "varchar(255)", Nullable: true})
				if _, set := fixture[field]; exists && !set {
					fixture[field] = Cell{Null: true}
				}
			}
			if exists {
				table.Rows = []Row{fixture}
			}
			snapshot.Tables = append(snapshot.Tables, table)
		}
	}
	if err := normalizeTrialResourceArchive(snapshot); err != nil {
		t.Fatal(err)
	}
	if err := normalizeExtendedCatalogArchive(snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}
