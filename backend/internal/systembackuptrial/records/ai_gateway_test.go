package records

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestTrialAIGatewayRoundTrip(t *testing.T) {
	source := trialFixture()
	source.Tables = append(source.Tables, gatewayFixture()...)
	var target []Table
	for _, table := range source.Tables {
		table.Columns = slices.Clone(table.Columns)
		for name := range trialReset[table.Name] {
			table.Columns = append(table.Columns, Column{Name: name, Type: "varchar(255)", Nullable: true})
		}
		switch table.Name {
		case "llm_models":
			table.Columns = append(table.Columns, Column{Name: "api_key", Type: "text", Nullable: true})
		case "routing_classifier_settings":
			table.Columns = append(table.Columns, Column{Name: "encrypted_api_key", Type: "text"})
		case "llm_model_user_grants":
			table.ForeignKeys = []ForeignKey{{Table: "users"}, {Table: "llm_models"}}
		}
		target = append(target, table)
	}
	var wire bytes.Buffer
	if err := Encode(&wire, source); err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(&wire, Limits{MaxRows: 100, MaxBytes: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	if !HasTrialAIGateway(decoded) {
		t.Fatal("Gateway scope was lost in the artifact")
	}
	plan, err := normalizeTrial(context.Background(), decoded, target, Placement{Namespace: "cm-drill-test", StorageClass: "isolated"})
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]Table)
	for _, table := range plan.Data.Tables {
		switch table.Name {
		case "llm_models":
			row := table.Rows[0]
			if !row["api_key"].Null || row["api_key_secret_ref"].String() != "cm-drill-test/model-credentials:token" ||
				row["runtime_model_id"].String() != "cm-deploy-fixture" || row["deployment_priority"].String() != "35" {
				t.Fatal("restore changed model identity or failed to isolate its credentials")
			}
		case "llm_model_user_grants":
			if seen["users"].Name == "" || seen["llm_models"].Name == "" ||
				table.Rows[0]["user_id"].String() != "1" || table.Rows[0]["model_id"].String() != "10" {
				t.Fatal("model access grant was not restored after its dependencies")
			}
		case "routing_classifier_settings":
			if row := table.Rows[0]; row["routing_mode"].String() != "difficulty" ||
				row["encrypted_api_key"].Null || row["encrypted_api_key"].String() != "" {
				t.Fatal("classifier routing was not restored with a fresh credential")
			}
		}
		seen[table.Name] = table
	}
	for name := range trialGatewayColumns {
		if seen[name].Name == "" {
			t.Fatalf("missing readback plan for %s", name)
		}
	}
}

func TestTrialAIGatewayRejectsBadRelationshipsAndCredentials(t *testing.T) {
	for _, test := range []struct {
		name   string
		table  string
		mutate func(*Table)
		want   error
	}{
		{"orphan grant", "llm_model_user_grants", func(table *Table) { table.Rows[0]["user_id"] = Text("99") }, ErrData},
		{"LDAP administrator only", "users", func(table *Table) { table.Rows[0]["auth_provider"] = Text("ldap") }, ErrTrialScope},
		{"inline credential", "llm_models", func(table *Table) {
			table.Columns = append(table.Columns, Column{Name: "api_key", Type: "text"})
			table.Rows[0]["api_key"] = Text("fixture-token")
		}, ErrSchema},
	} {
		t.Run(test.name, func(t *testing.T) {
			snapshot := trialFixture()
			snapshot.Tables = append(snapshot.Tables, gatewayFixture()...)
			for i := range snapshot.Tables {
				if snapshot.Tables[i].Name == test.table {
					test.mutate(&snapshot.Tables[i])
				}
			}
			if err := ValidateTrial(snapshot); !errors.Is(err, test.want) {
				t.Fatalf("ValidateTrial returned %v, want %v", err, test.want)
			}
		})
	}
}

func gatewayFixture() []Table {
	rows := map[string]Row{
		"llm_models": {"id": Text("10"), "runtime_model_id": Text("cm-deploy-fixture"), "deployment_priority": Text("35"),
			"api_key_secret_ref": Text("k8s-secret/source-ns/model-credentials:token")},
		"llm_runtime_model_aliases": {"alias": Text("default-model"), "model_id": Text("10")},
		"llm_model_user_grants":     {"model_id": Text("10"), "user_id": Text("1")},
		"routing_classifier_settings": {
			"id": Text("1"), "base_url": Text("https://classifier.example"), "timeout_ms": Text("2000"),
			"routing_mode": Text("difficulty"),
		},
	}
	var tables []Table
	for name, projection := range trialGatewayColumns {
		table := Table{Name: name, Engine: "InnoDB", PrimaryKey: trialPrimaryKeys(name)}
		row := make(Row)
		for _, field := range strings.Fields(projection) {
			table.Columns = append(table.Columns, Column{Name: field, Type: "varchar(255)", Nullable: true})
			value, ok := rows[name][field]
			if !ok {
				value = Cell{Null: true}
			}
			row[field] = value
		}
		if rows[name] != nil {
			table.Rows = []Row{row}
		}
		tables = append(tables, table)
	}
	return tables
}
