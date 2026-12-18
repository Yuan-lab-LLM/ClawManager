package records

import (
	"context"
	"maps"
	"slices"
	"strings"
)

var trialSkillHubColumns = map[string]string{
	"skills":                    "id user_id skill_key name description current_version_id source_type status visibility published_at published_by risk_level last_scanned_at last_scan_result_id created_at updated_at",
	"skill_versions":            "id skill_id blob_id version_no manifest_json source_type created_at updated_at",
	"skill_blobs":               "id content_hash archive_hash object_key file_name media_type size_bytes scan_status risk_level last_scanned_at last_scan_result_id created_at updated_at",
	"skill_scan_results":        "id blob_id engine risk_level status summary findings_json scanned_at created_at updated_at",
	"skill_hub_tags":            "id tag_key name description sort_order admin_only created_at updated_at",
	"skill_hub_tag_assignments": "id skill_id tag_id created_at",
}

type TrialCatalogContent struct {
	AIGateway      bool
	SkillHub       bool
	Resources      bool
	OpenClawConfig bool
	SiteSettings   bool
}

func trialCatalogContent(snapshot Snapshot) TrialCatalogContent {
	return TrialCatalogContent{
		AIGateway: HasTrialAIGateway(snapshot), SkillHub: HasTrialSkillHub(snapshot), Resources: HasTrialResources(snapshot),
		OpenClawConfig: hasCatalog(snapshot, trialOpenClawColumns), SiteSettings: hasCatalog(snapshot, trialSiteColumns),
	}
}

func (c TrialCatalogContent) apply(projections map[string]string, predicates map[string]capturePredicate) {
	if c.SkillHub {
		maps.Copy(projections, trialSkillHubColumns)
		if predicates != nil {
			addSkillHubPredicates(predicates)
		}
	}
	if c.AIGateway {
		maps.Copy(projections, trialGatewayColumns)
		if predicates != nil {
			addGatewayPredicates(predicates)
		}
	}
	if c.Resources {
		maps.Copy(projections, trialResourceColumns)
		if predicates != nil {
			addResourcePredicates(predicates)
		}
	}
	if c.OpenClawConfig {
		maps.Copy(projections, trialOpenClawColumns)
		if predicates != nil {
			addOpenClawPredicates(predicates)
		}
	}
	if c.SiteSettings {
		maps.Copy(projections, trialSiteColumns)
		if predicates != nil {
			addSitePredicates(predicates)
		}
	}
}

func addSkillHubPredicates(predicates map[string]capturePredicate) {
	eligible := `SELECT s.id FROM skills s JOIN skill_versions v ON v.id=s.current_version_id AND v.skill_id=s.id
		JOIN skill_blobs b ON b.id=v.blob_id WHERE s.status<>'deleted' AND b.object_key<>''`
	skill := "skill_id IN (" + eligible + ")"
	versions := " FROM skill_versions WHERE " + skill + " AND blob_id IN (SELECT id FROM skill_blobs WHERE object_key<>'')"
	dependentUsers := "SELECT user_id FROM skills WHERE id IN (" + eligible + ") UNION SELECT published_by FROM skills WHERE id IN (" + eligible + ")"
	for table, column := range map[string]string{"users": "id", "user_quotas": "user_id"} {
		if original, scoped := predicates[table]; scoped {
			original.clause += " OR " + column + " IN (" + dependentUsers + ")"
			predicates[table] = original
		}
	}
	predicates["skills"] = capturePredicate{clause: " WHERE id IN (" + eligible + ")"}
	predicates["skill_versions"] = capturePredicate{clause: " WHERE id IN (SELECT id" + versions + ")"}
	predicates["skill_blobs"] = capturePredicate{clause: " WHERE id IN (SELECT blob_id" + versions + ")"}
	predicates["skill_scan_results"] = capturePredicate{clause: " WHERE blob_id IN (SELECT blob_id" + versions + ")"}
	predicates["skill_hub_tag_assignments"] = capturePredicate{clause: " WHERE " + skill}
}

func HasTrialSkillHub(snapshot Snapshot) bool {
	return slices.ContainsFunc(snapshot.Tables, func(table Table) bool { return trialSkillHubColumns[table.Name] != "" })
}

func withoutTrialSkillHub(snapshot Snapshot) (Snapshot, error) {
	if !HasTrialSkillHub(snapshot) {
		return snapshot, nil
	}
	if err := validateSnapshot(snapshot); err != nil {
		return Snapshot{}, err
	}
	base := Snapshot{Version: snapshot.Version}
	rows := make(map[string]map[string]Row)
	localAdmin := false
	for _, table := range snapshot.Tables {
		projection := trialSkillHubColumns[table.Name]
		if projection == "" {
			base.Tables = append(base.Tables, table)
			if table.Name == "users" {
				rows["users"] = make(map[string]Row)
				for _, row := range table.Rows {
					id, provider := row["id"].String(), row["auth_provider"].String()
					rows["users"][id] = row
					localAdmin = localAdmin || (row["role"].String() == "admin" && row["is_active"].String() == "1" &&
						(provider == "" || provider == "local"))
				}
			}
			continue
		}
		if !slices.Equal(table.PrimaryKey, []string{"id"}) || len(table.ForeignKeys)+len(table.UniqueKeys) != 0 ||
			len(table.Columns) != len(strings.Fields(projection)) {
			return Snapshot{}, ErrSchema
		}
		for _, field := range table.Columns {
			if generatedColumn(field.Extra) || !strings.Contains(" "+projection+" ", " "+field.Name+" ") {
				return Snapshot{}, ErrSchema
			}
		}
		index := make(map[string]Row)
		for _, row := range table.Rows {
			id := row["id"].String()
			if !positiveID(id) {
				return Snapshot{}, ErrData
			}
			index[id] = row
		}
		rows[table.Name] = index
	}
	if len(rows) != len(trialSkillHubColumns)+1 {
		return Snapshot{}, ErrSchema
	}
	if !localAdmin {
		return Snapshot{}, ErrTrialScope
	}
	usedBlobs := make(map[string]bool)
	for _, version := range rows["skill_versions"] {
		blob := version["blob_id"].String()
		if rows["skills"][version["skill_id"].String()] == nil || rows["skill_blobs"][blob] == nil {
			return Snapshot{}, ErrData
		}
		usedBlobs[blob] = true
	}
	if len(usedBlobs) != len(rows["skill_blobs"]) {
		return Snapshot{}, ErrData
	}
	for id, skill := range rows["skills"] {
		version := rows["skill_versions"][skill["current_version_id"].String()]
		if version == nil || version["skill_id"].String() != id || rows["users"][skill["user_id"].String()] == nil ||
			(!skill["published_by"].Null && rows["users"][skill["published_by"].String()] == nil) ||
			skill["status"].String() == "deleted" || (skill["visibility"].String() != "public" && skill["visibility"].String() != "private") {
			return Snapshot{}, ErrData
		}
	}
	for _, scan := range rows["skill_scan_results"] {
		if rows["skill_blobs"][scan["blob_id"].String()] == nil {
			return Snapshot{}, ErrData
		}
	}
	for _, assignment := range rows["skill_hub_tag_assignments"] {
		if rows["skills"][assignment["skill_id"].String()] == nil || rows["skill_hub_tags"][assignment["tag_id"].String()] == nil {
			return Snapshot{}, ErrData
		}
	}
	return base, nil
}

// The target can contain the built-in tags installed by the schema migration.
// Reject user edits before replacing these defaults with the archived catalog.
func checkTrialSkillHubSeedTags(ctx context.Context, q queryer) error {
	type tag struct {
		name, description string
		order             int
		admin             bool
	}
	defaults := map[string]tag{
		"productivity":  {"Productivity", "Efficiency and workflow skills", 10, false},
		"coding":        {"Coding", "Software development skills", 20, false},
		"browser":       {"Browser", "Browser automation skills", 30, false},
		"data":          {"Data", "Data processing and analytics skills", 40, false},
		"communication": {"Communication", "Messaging and collaboration skills", 50, false},
		"automation":    {"Automation", "Task automation skills", 60, false},
		"research":      {"Research", "Research and information gathering skills", 70, false},
		"community":     {"Community", "Community shared skills", 80, false},
		"admin-curated": {"Admin Curated", "Curated by platform administrators", 90, true},
		"featured":      {"Featured", "Featured on the Skill Hub", 100, true},
	}
	rows, err := q.QueryContext(ctx, "SELECT tag_key,name,description,sort_order,admin_only FROM skill_hub_tags")
	if err != nil {
		return ErrDatabase
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var row tag
		if err := rows.Scan(&key, &row.name, &row.description, &row.order, &row.admin); err != nil {
			return ErrNotEmpty
		}
		expected, ok := defaults[key]
		if !ok || row != expected {
			return ErrNotEmpty
		}
		delete(defaults, key)
	}
	if rows.Err() != nil {
		return ErrDatabase
	}
	return nil
}
