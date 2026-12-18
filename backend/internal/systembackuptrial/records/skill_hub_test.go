package records

import (
	"errors"
	"strings"
	"testing"
)

func TestTrialSkillHubPreservesOwnedCatalogAlongsideGateway(t *testing.T) {
	source := trialFixture()
	source.Tables = append(source.Tables, gatewayFixture()...)
	skillRows := map[string]Row{
		"skills":                    {"id": Text("20"), "user_id": Text("1"), "visibility": Text("private"), "current_version_id": Text("21")},
		"skill_versions":            {"id": Text("21"), "skill_id": Text("20"), "blob_id": Text("22")},
		"skill_blobs":               {"id": Text("22"), "scan_status": Text("completed")},
		"skill_scan_results":        {"id": Text("23"), "blob_id": Text("22")},
		"skill_hub_tags":            {"id": Text("24")},
		"skill_hub_tag_assignments": {"id": Text("25"), "skill_id": Text("20"), "tag_id": Text("24")},
	}
	for name, fields := range trialSkillHubColumns {
		table := Table{Name: name, Engine: "InnoDB", PrimaryKey: []string{"id"}}
		row := make(Row)
		for _, field := range strings.Fields(fields) {
			table.Columns = append(table.Columns, Column{Name: field, Type: "varchar(255)", Nullable: true})
			if value, ok := skillRows[name][field]; ok {
				row[field] = value
			} else {
				row[field] = Cell{Null: true}
			}
		}
		table.Rows = []Row{row}
		source.Tables = append(source.Tables, table)
	}
	if err := ValidateTrial(source); err != nil {
		t.Fatal(err)
	}
	for _, table := range source.Tables {
		if table.Name == "skills" {
			table.Rows[0]["user_id"] = Text("missing")
		}
	}
	if err := ValidateTrial(source); !errors.Is(err, ErrData) {
		t.Fatalf("expected an orphaned private skill to be rejected, got %v", err)
	}
}
