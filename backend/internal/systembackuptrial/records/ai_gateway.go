package records

import (
	"maps"
	"slices"
	"strings"
)

// Credentials and live gateway state have no projection. Target credentials
// are supplied through the retained references or configured after activation.
var trialGatewayColumns = map[string]string{
	"llm_models":                  "id runtime_model_id visibility_scope access_policy_version display_name description provider_type protocol_type model_kind image_generation_enabled image_edit_enabled image_price_per_image model_group deployment_priority max_concurrent_requests context_window_tokens quality_tier base_url provider_model_name reasoning_enabled reasoning_control_mode supports_tools tools_support_override supports_vision vision_support_override capability_source api_key_secret_ref is_secure is_active input_price output_price currency created_at updated_at provider_models_json",
	"llm_runtime_model_aliases":   "alias model_id created_at",
	"llm_runtime_provider_refs":   "provider_id model_ref model_id",
	"llm_model_user_grants":       "model_id user_id created_at",
	"routing_classifier_settings": "id base_url timeout_ms routing_mode updated_at",
}

func TrialRegisteredSourceTables(team bool, content TrialCatalogContent) []string {
	tables := TrialSourceTables()
	if team {
		tables = TrialTeamSourceTables()
	}
	if content.AIGateway {
		tables = append(tables, slices.Sorted(maps.Keys(trialGatewayColumns))...)
	}
	if content.SkillHub {
		tables = append(tables, slices.Sorted(maps.Keys(trialSkillHubColumns))...)
	}
	if content.Resources {
		tables = append(tables, slices.Sorted(maps.Keys(trialResourceColumns))...)
	}
	if content.OpenClawConfig {
		tables = append(tables, slices.Sorted(maps.Keys(trialOpenClawColumns))...)
	}
	if content.SiteSettings {
		tables = append(tables, slices.Sorted(maps.Keys(trialSiteColumns))...)
	}
	return tables
}

func isTrialCatalogTable(name string) bool {
	return trialGatewayColumns[name] != "" || trialSkillHubColumns[name] != "" ||
		trialResourceColumns[name] != "" || extendedCatalogColumn(name) != ""
}

func trialPrimaryKeys(table string) []string {
	switch table {
	case "llm_runtime_model_aliases":
		return []string{"alias"}
	case "llm_runtime_provider_refs":
		return []string{"provider_id", "model_ref"}
	case "llm_model_user_grants":
		return []string{"model_id", "user_id"}
	case "northbound_caller_policies":
		return []string{"user_id"}
	default:
		return []string{trialPrimaryKey(table)}
	}
}

func addGatewayPredicates(predicates map[string]capturePredicate) {
	owners := predicates["users"]
	predicates["llm_model_user_grants"] = capturePredicate{
		clause: " WHERE user_id IN (SELECT id FROM users" + owners.clause + ")",
		args:   owners.args,
	}
	for _, table := range []string{"llm_runtime_model_aliases", "llm_runtime_provider_refs"} {
		predicates[table] = capturePredicate{clause: " WHERE model_id IN (SELECT id FROM llm_models)"}
	}
}

func catalogOnlyPredicates() map[string]capturePredicate {
	admin := "SELECT id FROM (SELECT id FROM users WHERE is_active=1 AND role='admin' AND auth_provider IN ('','local') ORDER BY id LIMIT 1) admin"
	predicates := map[string]capturePredicate{
		"users":       {clause: " WHERE id IN (" + admin + ")"},
		"user_quotas": {clause: " WHERE user_id IN (" + admin + ")"},
		"instances":   {clause: " WHERE 1=0"},
	}
	maps.Copy(predicates, trialStartupPredicates(capturePredicate{clause: "1=0"}))
	return predicates
}

func HasTrialAIGateway(snapshot Snapshot) bool {
	return slices.ContainsFunc(snapshot.Tables, func(table Table) bool {
		return trialGatewayColumns[table.Name] != ""
	})
}

func withoutTrialGateway(snapshot Snapshot) (Snapshot, error) {
	if !HasTrialAIGateway(snapshot) {
		return snapshot, nil
	}
	if err := validateSnapshot(snapshot); err != nil {
		return Snapshot{}, err
	}
	base := Snapshot{Version: snapshot.Version}
	tables := make(map[string]Table)
	users, models := make(map[string]bool), make(map[string]bool)
	localAdmin := false
	for _, table := range snapshot.Tables {
		projection := trialGatewayColumns[table.Name]
		if projection == "" {
			base.Tables = append(base.Tables, table)
			if table.Name == "users" {
				for _, row := range table.Rows {
					users[row["id"].String()] = true
					provider := row["auth_provider"].String()
					localAdmin = localAdmin || (row["role"].String() == "admin" && row["is_active"].String() == "1" &&
						(provider == "" || provider == "local"))
				}
			}
			continue
		}
		if !slices.Equal(table.PrimaryKey, trialPrimaryKeys(table.Name)) ||
			len(table.Columns) != len(strings.Fields(projection)) || len(table.ForeignKeys)+len(table.UniqueKeys) != 0 {
			return Snapshot{}, ErrSchema
		}
		for _, column := range table.Columns {
			if generatedColumn(column.Extra) || !strings.Contains(" "+projection+" ", " "+column.Name+" ") {
				return Snapshot{}, ErrSchema
			}
		}
		tables[table.Name] = table
	}
	if len(tables) != len(trialGatewayColumns) {
		return Snapshot{}, ErrSchema
	}
	if !localAdmin {
		return Snapshot{}, ErrTrialScope
	}
	for _, row := range tables["llm_models"].Rows {
		if !positiveID(row["id"].String()) {
			return Snapshot{}, ErrData
		}
		models[row["id"].String()] = true
	}
	for _, name := range []string{"llm_runtime_model_aliases", "llm_runtime_provider_refs", "llm_model_user_grants"} {
		for _, row := range tables[name].Rows {
			if !models[row["model_id"].String()] || (name == "llm_model_user_grants" && !users[row["user_id"].String()]) {
				return Snapshot{}, ErrData
			}
		}
	}
	for _, row := range tables["routing_classifier_settings"].Rows {
		if row["id"].String() != "1" {
			return Snapshot{}, ErrData
		}
	}
	return base, nil
}

func planTrialCatalogTable(source, target Table, namespace string) (Table, error) {
	reset := map[string]Cell{}
	switch source.Name {
	case "llm_models":
		reset["api_key"] = Cell{Null: true}
	case "routing_classifier_settings":
		reset["encrypted_api_key"] = Text("")
	case "egress_private_exceptions":
		reset["enabled"] = Text("0")
	case "audit_logs":
		reset["details"] = Cell{Null: true}
		reset["ip_address"] = Cell{Null: true}
	case "enterprise_auth_settings":
		reset["enabled"] = Text("0")
		reset["allow_local_fallback"] = Text("1")
		reset["ldap_skip_tls_verify"] = Text("0")
		reset["ldap_tls_ca_file"] = Text("")
		reset["ldap_bind_password_ciphertext"] = Cell{Null: true}
	case "northbound_admin_settings":
		reset["api_enabled"] = Text("0")
		reset["external_node_port"] = Text("0")
		reset["require_explicit_callers"] = Text("1")
		reset["owner_teams_enabled"] = Text("0")
		reset["owner_team_creation_user_id"] = Text("0")
	case "northbound_caller_policies":
		reset["enabled"] = Text("0")
	}
	columns := make(map[string]Column, len(target.Columns))
	out := source
	out.ForeignKeys = target.ForeignKeys
	out.Columns = append([]Column(nil), source.Columns...)
	out.Rows = nil
	for _, column := range target.Columns {
		columns[column.Name] = column
		if generatedColumn(column.Extra) || hasColumn(source, column.Name) {
			continue
		}
		if _, ok := reset[column.Name]; ok {
			out.Columns = append(out.Columns, column)
			continue
		}
		if !column.Nullable && column.Default == nil {
			return Table{}, ErrSchema
		}
	}
	for _, column := range source.Columns {
		match, ok := columns[column.Name]
		if !ok || match.Type != column.Type || generatedColumn(match.Extra) {
			return Table{}, ErrSchema
		}
	}
	for _, archived := range source.Rows {
		row := cloneRow(archived)
		if source.Name == "openclaw_config_resources" {
			switch row["resource_type"].String() {
			case "channel", "scheduled_task":
				row["enabled"] = Text("0")
			}
		}
		if source.Name == "llm_models" && !row["api_key_secret_ref"].Null {
			ref, err := targetModelSecretRef(row["api_key_secret_ref"].String(), namespace)
			if err != nil {
				return Table{}, err
			}
			row["api_key_secret_ref"] = ref
		}
		for _, column := range out.Columns {
			if value, ok := reset[column.Name]; ok {
				row[column.Name] = value
			}
			if row[column.Name].Null && !columns[column.Name].Nullable {
				return Table{}, ErrSchema
			}
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}

// Explicitly bind both short and qualified references to the isolated app
// namespace so a restored model cannot resolve a source cluster credential.
func targetModelSecretRef(value, namespace string) (Cell, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return Cell{Null: true}, nil
	}
	name, key, ok := strings.Cut(strings.TrimPrefix(value, "k8s-secret/"), ":")
	if _, localName, qualified := strings.Cut(name, "/"); qualified {
		name = localName
	}
	name, key = strings.TrimSpace(name), strings.TrimSpace(key)
	if !ok || name == "" || key == "" || strings.Contains(name, "/") {
		return Cell{}, ErrData
	}
	return Text(namespace + "/" + name + ":" + key), nil
}
