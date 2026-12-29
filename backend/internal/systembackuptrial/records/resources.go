package records

import (
	"encoding/json"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

var trialResourceColumns = map[string]string{
	"system_image_settings":     "id instance_type runtime_type runtime_variant display_name image is_enabled created_at updated_at",
	"egress_private_exceptions": "id scope_type scope_id cidr port enabled description created_by created_at updated_at",
	"security_scan_configs":     "id default_mode quick_analyzers_json deep_analyzers_json quick_timeout_seconds deep_timeout_seconds allow_fallback updated_by created_at updated_at",
	"security_scan_jobs":        "id asset_type scan_mode status requested_by scope_json total_items completed_items failed_items current_item_name started_at finished_at created_at updated_at",
	"security_scan_job_items":   "id job_id asset_type asset_id asset_name status progress_pct risk_level summary scan_result_id cached_result error_message started_at finished_at created_at updated_at",
	"security_scan_reports":     "id job_id summary_json created_at updated_at",
	"audit_logs":                "id user_id action resource_type resource_id created_at",
}

const recentTrialScanJobs = 50
const recentTrialAuditLogs = 500

func addResourcePredicates(predicates map[string]capturePredicate) {
	users, instances := predicates["users"], predicates["instances"]
	predicates["egress_private_exceptions"] = capturePredicate{
		clause: " WHERE (scope_type='user' AND scope_id IN (SELECT id FROM users" + users.clause +
			")) OR (scope_type='instance' AND scope_id IN (SELECT id FROM instances" + instances.clause + "))",
		args: slices.Concat(users.args, instances.args),
	}
	predicates["security_scan_configs"] = capturePredicate{clause: " WHERE id=1"}
	recentJobs := "SELECT id FROM (SELECT id FROM security_scan_jobs WHERE status IN ('completed','failed','partial_failed')" +
		" ORDER BY id DESC LIMIT " + strconv.Itoa(recentTrialScanJobs) + ") recent_jobs"
	predicates["security_scan_jobs"] = capturePredicate{clause: " WHERE id IN (" + recentJobs + ")"}
	for _, name := range []string{"security_scan_job_items", "security_scan_reports"} {
		predicates[name] = capturePredicate{clause: " WHERE job_id IN (" + recentJobs + ")"}
	}
	predicates["audit_logs"] = capturePredicate{
		clause: " WHERE id IN (SELECT id FROM (SELECT id FROM audit_logs ORDER BY id DESC LIMIT " +
			strconv.Itoa(recentTrialAuditLogs) + ") recent_audit)",
	}
}

func HasTrialResources(snapshot Snapshot) bool {
	return slices.ContainsFunc(snapshot.Tables, func(table Table) bool {
		return trialResourceColumns[table.Name] != ""
	})
}

func trialResourceReferences(snapshot Snapshot) (users, instances, scanResults map[string]bool, localAdmin bool) {
	users, instances, scanResults = make(map[string]bool), make(map[string]bool), make(map[string]bool)
	for _, table := range snapshot.Tables {
		switch table.Name {
		case "users":
			for _, row := range table.Rows {
				users[row["id"].String()] = true
				provider := row["auth_provider"].String()
				localAdmin = localAdmin || (row["role"].String() == "admin" && row["is_active"].String() == "1" &&
					(provider == "" || provider == "local"))
			}
		case "instances":
			for _, row := range table.Rows {
				instances[row["id"].String()] = true
			}
		case "skill_scan_results":
			for _, row := range table.Rows {
				scanResults[row["id"].String()] = true
			}
		}
	}
	return users, instances, scanResults, localAdmin
}

var trialResourceActors = map[string]string{
	"egress_private_exceptions": "created_by",
	"security_scan_configs":     "updated_by",
	"security_scan_jobs":        "requested_by",
	"audit_logs":                "user_id",
}

// A historical record can outlive its source actor or have a reference to a
// Skill Hub scan result outside this backup. Keep only references in scope.
func normalizeTrialResourceArchive(snapshot Snapshot) error {
	users, _, scans, _ := trialResourceReferences(snapshot)
	for _, table := range snapshot.Tables {
		if column := trialResourceActors[table.Name]; column != "" {
			for _, row := range table.Rows {
				if !users[row[column].String()] {
					row[column] = Cell{Null: true}
				}
			}
		}
		if table.Name == "security_scan_job_items" {
			for _, row := range table.Rows {
				if !scans[row["scan_result_id"].String()] {
					row["scan_result_id"] = Cell{Null: true}
				}
			}
		}
		if table.Name == "security_scan_reports" {
			for _, row := range table.Rows {
				report, err := trialSecurityReport(row["summary_json"], true)
				if err != nil {
					return err
				}
				row["summary_json"] = report
			}
		}
	}
	return nil
}

// Older reports embed the scanner Deployment configuration, including its
// provider credentials. Keep the report and its portable scanning settings.
func trialSecurityReport(cell Cell, redact bool) (Cell, error) {
	var report map[string]json.RawMessage
	if strictJSON(cell.Bytes) != nil || json.Unmarshal(cell.Bytes, &report) != nil || report == nil {
		return Cell{}, ErrData
	}
	for field, raw := range report {
		if !strings.EqualFold(field, "config") {
			continue
		}
		var settings map[string]json.RawMessage
		if json.Unmarshal(raw, &settings) != nil {
			return Cell{}, ErrData
		}
		for key := range settings {
			switch key {
			case "active_mode", "default_mode", "quick_analyzers", "deep_analyzers", "quick_timeout_seconds", "deep_timeout_seconds", "allow_fallback", "scanner_status":
			default:
				if !redact {
					return Cell{}, ErrData
				}
				delete(settings, key)
			}
		}
		encoded, err := json.Marshal(settings)
		if err != nil {
			return Cell{}, ErrData
		}
		report[field] = encoded
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		return Cell{}, ErrData
	}
	return Text(string(encoded)), nil
}

func withoutTrialResources(snapshot Snapshot) (Snapshot, error) {
	if err := validateSnapshot(snapshot); err != nil {
		return Snapshot{}, err
	}
	base := Snapshot{Version: snapshot.Version}
	tables := make(map[string]Table)
	users, instances, scans, localAdmin := trialResourceReferences(snapshot)
	for _, table := range snapshot.Tables {
		projection := trialResourceColumns[table.Name]
		if projection == "" {
			base.Tables = append(base.Tables, table)
			continue
		}
		if !slices.Equal(table.PrimaryKey, []string{"id"}) || len(table.ForeignKeys)+len(table.UniqueKeys) != 0 ||
			len(table.Columns) != len(strings.Fields(projection)) {
			return Snapshot{}, ErrSchema
		}
		for _, column := range table.Columns {
			if generatedColumn(column.Extra) || !strings.Contains(" "+projection+" ", " "+column.Name+" ") {
				return Snapshot{}, ErrSchema
			}
		}
		for _, row := range table.Rows {
			if !positiveID(row["id"].String()) {
				return Snapshot{}, ErrData
			}
			if column := trialResourceActors[table.Name]; column != "" && !row[column].Null && !users[row[column].String()] {
				return Snapshot{}, ErrData
			}
		}
		tables[table.Name] = table
	}
	if len(tables) != len(trialResourceColumns) {
		return Snapshot{}, ErrSchema
	}
	if !localAdmin {
		return Snapshot{}, ErrTrialScope
	}
	for _, rule := range tables["egress_private_exceptions"].Rows {
		scope, id := rule["scope_type"].String(), rule["scope_id"].String()
		_, cidrErr := netip.ParsePrefix(rule["cidr"].String())
		port, portErr := strconv.Atoi(rule["port"].String())
		if (!(scope == "user" && users[id]) && !(scope == "instance" && instances[id])) ||
			cidrErr != nil || portErr != nil || port < 1 || port > 65535 {
			return Snapshot{}, ErrData
		}
	}
	for _, row := range tables["security_scan_configs"].Rows {
		if row["id"].String() != "1" {
			return Snapshot{}, ErrData
		}
	}
	if len(tables["security_scan_jobs"].Rows) > recentTrialScanJobs || len(tables["audit_logs"].Rows) > recentTrialAuditLogs {
		return Snapshot{}, ErrCapacity
	}
	jobs := make(map[string]bool)
	for _, row := range tables["security_scan_jobs"].Rows {
		switch row["status"].String() {
		case "completed", "failed", "partial_failed":
		default:
			return Snapshot{}, ErrData
		}
		jobs[row["id"].String()] = true
	}
	for _, row := range tables["security_scan_reports"].Rows {
		if !jobs[row["job_id"].String()] {
			return Snapshot{}, ErrData
		}
		if _, err := trialSecurityReport(row["summary_json"], false); err != nil {
			return Snapshot{}, err
		}
	}
	for _, row := range tables["security_scan_job_items"].Rows {
		if !jobs[row["job_id"].String()] ||
			(!row["scan_result_id"].Null && !scans[row["scan_result_id"].String()]) {
			return Snapshot{}, ErrData
		}
	}
	return base, nil
}
