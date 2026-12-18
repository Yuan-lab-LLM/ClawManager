package records

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
)

var trialOpenClawColumns = map[string]string{
	"openclaw_config_resources":     "id user_id resource_type resource_key name description enabled version tags_json content_json created_at updated_at",
	"openclaw_config_bundles":       "id user_id name description enabled version created_at updated_at",
	"openclaw_config_bundle_items":  "id bundle_id resource_id sort_order required created_at",
	"openclaw_config_bundle_skills": "id bundle_id skill_id sort_order required created_at",
}

var trialSiteColumns = map[string]string{
	"custom_team_templates":      "id user_id name intent requested_member_count resolved_member_count spec_json revision resource_scope created_at updated_at",
	"enterprise_auth_settings":   "id provider enabled allow_local_fallback sync_role ldap_host ldap_port ldap_use_tls ldap_start_tls ldap_skip_tls_verify ldap_tls_ca_file ldap_tls_server_name ldap_bind_dn ldap_base_dn ldap_user_filter ldap_username_attribute ldap_email_attribute ldap_group_base_dn ldap_group_filter ldap_admin_group_dns ldap_default_role version updated_by created_at updated_at",
	"northbound_admin_settings":  "id api_enabled external_node_port require_explicit_callers challenge_ttl_seconds access_token_ttl_seconds refresh_token_ttl_seconds core_request_timeout_seconds challenge_rate_per_minute login_rate_per_minute account_login_rate_per_minute create_rate_per_minute query_rate_per_minute share_rate_per_minute max_pending_operations operation_tick_milliseconds operation_lease_seconds operation_max_attempts allowed_lite_types allowed_pro_types lite_cpu_cores lite_memory_gb lite_disk_gb pro_cpu_cores pro_memory_gb pro_disk_gb workbuddy_pro_cpu_cores workbuddy_pro_memory_gb workbuddy_pro_disk_gb version updated_by owner_teams_enabled owner_team_creation_user_id created_at updated_at",
	"northbound_caller_policies": "user_id enabled scopes_json updated_by created_at updated_at",
	"risk_rules":                 "id rule_id display_name description pattern severity action is_enabled sort_order created_at updated_at",
}

func extendedCatalogColumn(table string) string {
	if columns := trialOpenClawColumns[table]; columns != "" {
		return columns
	}
	return trialSiteColumns[table]
}

func addOpenClawPredicates(predicates map[string]capturePredicate) {
	owners := predicates["users"]
	selection := " WHERE user_id IN (SELECT id FROM users" + owners.clause + ")"
	for _, table := range []string{"openclaw_config_resources", "openclaw_config_bundles"} {
		predicates[table] = capturePredicate{clause: selection, args: owners.args}
	}
	for _, table := range []string{"openclaw_config_bundle_items", "openclaw_config_bundle_skills"} {
		predicates[table] = capturePredicate{
			clause: " WHERE bundle_id IN (SELECT id FROM openclaw_config_bundles" + selection + ")",
			args:   owners.args,
		}
	}
}

func addSitePredicates(predicates map[string]capturePredicate) {
	owners := predicates["users"]
	selection := " WHERE user_id IN (SELECT id FROM users" + owners.clause + ")"
	predicates["custom_team_templates"] = capturePredicate{clause: selection + " AND resource_scope='cm'", args: owners.args}
	predicates["northbound_caller_policies"] = capturePredicate{clause: selection, args: owners.args}
	predicates["enterprise_auth_settings"] = capturePredicate{clause: " WHERE provider='ldap'"}
}

func hasCatalog(snapshot Snapshot, columns map[string]string) bool {
	return slices.ContainsFunc(snapshot.Tables, func(table Table) bool { return columns[table.Name] != "" })
}

// Keep configuration JSON editable. Credentials with recognized field names
// are removed before writing the archive, including in nested account lists.
func portableTrialConfig(raw Cell) (Cell, error) {
	if strictJSON(raw.Bytes) != nil {
		return Cell{}, ErrData
	}
	var object map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw.Bytes))
	decoder.UseNumber()
	if err := decoder.Decode(&object); err != nil || object == nil {
		return Cell{}, ErrData
	}
	redactTrialConfig(object)
	encoded, err := json.Marshal(object)
	if err != nil {
		return Cell{}, ErrData
	}
	return Text(string(encoded)), nil
}

func redactTrialConfig(value any) {
	switch value := value.(type) {
	case map[string]any:
		for field, child := range value {
			normalized := strings.Map(func(r rune) rune {
				if unicode.IsLetter(r) || unicode.IsDigit(r) {
					return unicode.ToLower(r)
				}
				return -1
			}, field)
			switch {
			case strings.HasSuffix(normalized, "token"), strings.HasSuffix(normalized, "secret"),
				strings.HasSuffix(normalized, "password"), strings.HasSuffix(normalized, "apikey"),
				strings.HasSuffix(normalized, "privatekey"), strings.HasSuffix(normalized, "webhookurl"),
				strings.HasSuffix(normalized, "secretkey"), strings.HasSuffix(normalized, "secretaccesskey"),
				normalized == "authorization", normalized == "credentials", normalized == "headers",
				normalized == "cookie", normalized == "cookies", normalized == "env", normalized == "environment":
				delete(value, field)
			default:
				redactTrialConfig(child)
			}
		}
	case []any:
		for _, child := range value {
			redactTrialConfig(child)
		}
	}
}

func extendedConfigColumn(table string) string {
	switch table {
	case "openclaw_config_resources":
		return "content_json"
	case "custom_team_templates":
		return "spec_json"
	default:
		return ""
	}
}

func normalizeExtendedCatalogArchive(snapshot Snapshot) error {
	users, _, _, _ := trialResourceReferences(snapshot)
	for _, table := range snapshot.Tables {
		if extendedCatalogColumn(table.Name) == "" {
			continue
		}
		for _, row := range table.Rows {
			if cell, ok := row["updated_by"]; ok && !cell.Null && !users[cell.String()] {
				row["updated_by"] = Cell{Null: true}
			}
			if column := extendedConfigColumn(table.Name); column != "" {
				config, err := portableTrialConfig(row[column])
				if err != nil {
					return err
				}
				row[column] = config
			}
		}
	}
	return nil
}

func withoutExtendedTrialCatalogs(snapshot Snapshot) (Snapshot, error) {
	openclaw, site := hasCatalog(snapshot, trialOpenClawColumns), hasCatalog(snapshot, trialSiteColumns)
	if !openclaw && !site {
		return snapshot, nil
	}
	if (openclaw && !HasTrialSkillHub(snapshot)) || (site && !HasTrialResources(snapshot)) {
		return Snapshot{}, ErrSchema
	}
	if err := validateSnapshot(snapshot); err != nil {
		return Snapshot{}, err
	}
	users, _, _, admin := trialResourceReferences(snapshot)
	if !admin {
		return Snapshot{}, ErrTrialScope
	}
	base := Snapshot{Version: snapshot.Version}
	tables := make(map[string]Table)
	for _, table := range snapshot.Tables {
		projection := extendedCatalogColumn(table.Name)
		if projection == "" {
			base.Tables = append(base.Tables, table)
			if table.Name == "skills" {
				tables[table.Name] = table
			}
			continue
		}
		if !slices.Equal(table.PrimaryKey, trialPrimaryKeys(table.Name)) || len(table.ForeignKeys)+len(table.UniqueKeys) != 0 ||
			len(table.Columns) != len(strings.Fields(projection)) {
			return Snapshot{}, ErrSchema
		}
		for _, field := range strings.Fields(projection) {
			if !hasColumn(table, field) {
				return Snapshot{}, ErrSchema
			}
		}
		for _, row := range table.Rows {
			if !positiveID(row[table.PrimaryKey[0]].String()) {
				return Snapshot{}, ErrData
			}
			for _, field := range []string{"user_id", "updated_by"} {
				if value, ok := row[field]; ok && !value.Null && !users[value.String()] {
					return Snapshot{}, ErrData
				}
			}
			if column := extendedConfigColumn(table.Name); column != "" {
				config, err := portableTrialConfig(row[column])
				if err != nil || config.String() != row[column].String() {
					return Snapshot{}, ErrData
				}
			}
		}
		tables[table.Name] = table
	}
	for _, scope := range []struct {
		included bool
		columns  map[string]string
	}{{openclaw, trialOpenClawColumns}, {site, trialSiteColumns}} {
		if scope.included {
			for name := range scope.columns {
				if _, ok := tables[name]; !ok {
					return Snapshot{}, ErrSchema
				}
			}
		}
	}
	if openclaw {
		if err := validateTrialOpenClawLinks(tables); err != nil {
			return Snapshot{}, err
		}
	}
	for _, row := range tables["custom_team_templates"].Rows {
		if row["resource_scope"].String() != "cm" {
			return Snapshot{}, ErrData
		}
	}
	if site {
		settings := tables["northbound_admin_settings"].Rows
		if len(settings) != 1 || settings[0]["id"].String() != "1" {
			return Snapshot{}, ErrData
		}
		ldap := tables["enterprise_auth_settings"].Rows
		if len(ldap) > 1 || (len(ldap) == 1 && ldap[0]["provider"].String() != "ldap") {
			return Snapshot{}, ErrData
		}
	}
	return base, nil
}

func validateTrialOpenClawLinks(tables map[string]Table) error {
	skills, ok := tables["skills"]
	if !ok {
		return ErrSchema
	}
	owners := func(name string) map[string]string {
		result := make(map[string]string)
		for _, row := range tables[name].Rows {
			result[row["id"].String()] = row["user_id"].String()
		}
		return result
	}
	bundles := owners("openclaw_config_bundles")
	resources := owners("openclaw_config_resources")
	for _, row := range tables["openclaw_config_bundle_items"].Rows {
		bundle := bundles[row["bundle_id"].String()]
		if bundle == "" || bundle != resources[row["resource_id"].String()] {
			return ErrData
		}
	}
	skillOwners := make(map[string]string)
	for _, row := range skills.Rows {
		if strings.EqualFold(row["status"].String(), "active") &&
			strings.EqualFold(strings.TrimSpace(row["source_type"].String()), "uploaded") {
			skillOwners[row["id"].String()] = row["user_id"].String()
		}
	}
	for _, row := range tables["openclaw_config_bundle_skills"].Rows {
		owner := bundles[row["bundle_id"].String()]
		if owner == "" || owner != skillOwners[row["skill_id"].String()] {
			return ErrTrialScope
		}
	}
	return nil
}
