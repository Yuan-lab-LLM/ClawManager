package records

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestTrialResourcesRestoresScopedPoliciesAndReportMetadata(t *testing.T) {
	snapshot := trialFixture()
	snapshot.Tables = append(snapshot.Tables, trialResourceFixture()...)
	if err := ValidateTrial(snapshot); !errors.Is(err, ErrData) {
		t.Fatalf("unfiltered catalog was accepted: %v", err)
	}
	if err := normalizeTrialResourceArchive(snapshot); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTrial(snapshot); err != nil {
		t.Fatal(err)
	}
	var target []Table
	for _, archived := range snapshot.Tables {
		table := archived
		table.Columns = slices.Clone(archived.Columns)
		if table.Name == "audit_logs" {
			table.Columns = append(table.Columns, Column{Name: "details", Type: "json", Nullable: true},
				Column{Name: "ip_address", Type: "varchar(45)", Nullable: true})
		}
		target = append(target, table)
	}
	plan, err := normalizeTrial(context.Background(), snapshot, target, Placement{Namespace: "cm-drill-test", StorageClass: "test"})
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]Row)
	for _, table := range plan.Data.Tables {
		if len(table.Rows) != 0 {
			seen[table.Name] = table.Rows[0]
		}
	}
	if seen["system_image_settings"]["image"].String() != "registry.example/agent:fixture" ||
		seen["egress_private_exceptions"]["enabled"].String() != "0" ||
		seen["egress_private_exceptions"]["cidr"].String() != "10.20.0.0/24" {
		t.Fatal("image catalog or disabled egress rule did not survive restore")
	}
	report := seen["security_scan_reports"]["summary_json"].String()
	if strings.Contains(report, "fixture-secret") || strings.Contains(report, "skill_scanner_config") ||
		!strings.Contains(report, `"default_mode":"quick"`) || !strings.Contains(report, `"risk_counts"`) {
		t.Fatalf("report settings were not normalized: %s", report)
	}
	audit := seen["audit_logs"]
	if audit["action"].String() != "fixture_action" || !audit["user_id"].Null || !audit["details"].Null || !audit["ip_address"].Null ||
		!seen["security_scan_job_items"]["scan_result_id"].Null {
		t.Fatal("unrestored references or audit payload were retained")
	}
}

func TestTrialResourcesRejectsUnscopedRulesAndReplayableScans(t *testing.T) {
	for _, test := range []struct{ table, field, value string }{
		{"egress_private_exceptions", "scope_id", "99"},
		{"security_scan_jobs", "status", "running"},
		{"security_scan_reports", "job_id", "99"},
	} {
		t.Run(test.table, func(t *testing.T) {
			snapshot := trialFixture()
			snapshot.Tables = append(snapshot.Tables, trialResourceFixture()...)
			if err := normalizeTrialResourceArchive(snapshot); err != nil {
				t.Fatal(err)
			}
			for _, table := range snapshot.Tables {
				if table.Name == test.table {
					table.Rows[0][test.field] = Text(test.value)
				}
			}
			if err := ValidateTrial(snapshot); !errors.Is(err, ErrData) {
				t.Fatalf("invalid reference or running job was accepted: %v", err)
			}
		})
	}
}

func trialResourceFixture() []Table {
	rows := map[string]Row{
		"system_image_settings":     {"id": Text("1"), "image": Text("registry.example/agent:fixture")},
		"egress_private_exceptions": {"id": Text("2"), "scope_type": Text("instance"), "scope_id": Text("7"), "cidr": Text("10.20.0.0/24"), "port": Text("443"), "enabled": Text("1")},
		"security_scan_configs":     {"id": Text("1"), "default_mode": Text("quick")},
		"security_scan_jobs":        {"id": Text("3"), "status": Text("completed")},
		"security_scan_job_items":   {"id": Text("4"), "job_id": Text("3"), "scan_result_id": Text("77")},
		"security_scan_reports":     {"id": Text("5"), "job_id": Text("3"), "summary_json": Text(`{"config":{"default_mode":"quick","skill_scanner_config":{"llm_api_key":"fixture-secret"}},"risk_counts":{"high":1}}`)},
		"audit_logs":                {"id": Text("6"), "action": Text("fixture_action"), "user_id": Text("99")},
	}
	var tables []Table
	for name, projection := range trialResourceColumns {
		table := Table{Name: name, Engine: "InnoDB", PrimaryKey: []string{"id"}}
		row := make(Row)
		for _, field := range strings.Fields(projection) {
			table.Columns = append(table.Columns, Column{Name: field, Type: "varchar(255)", Nullable: true})
			value, ok := rows[name][field]
			if !ok {
				value = Cell{Null: true}
			}
			row[field] = value
		}
		table.Rows = []Row{row}
		tables = append(tables, table)
	}
	return tables
}
