package records

import (
	"slices"
	"strconv"
)

type TrialTeamInstancePlacement struct {
	Workspace, Environment string
}

type TrialTeamPlacement struct {
	Scope                                             TrialTeamScope
	Combined                                          bool
	SharedClaim, SharedNamespace, SharedClass, Secret string
	Instances                                         map[string]TrialTeamInstancePlacement
}

func planTrialTeamTable(source, target Table, placements []*TrialTeamPlacement) (Table, error) {
	out := source
	out.Columns = append([]Column(nil), source.Columns...)
	out.Rows = nil
	out.ForeignKeys = target.ForeignKeys
	byID := make(map[string]*TrialTeamPlacement, len(placements))
	for _, placement := range placements {
		byID[strconv.FormatInt(placement.Scope.ID, 10)] = placement
	}
	resets := map[string]Cell{}
	switch source.Name {
	case "teams":
		resets = map[string]Cell{
			"redis_url_secret_name": {}, "redis_url_secret_key": Text("CLAWMANAGER_TEAM_REDIS_URL"),
			"team_token_secret_name": {}, "team_token_secret_key": Text("CLAWMANAGER_TEAM_TOKEN"),
			"redis_events_last_id": Text("0-0"), "shared_pvc_name": {},
			"shared_pvc_namespace": {}, "storage_class": {},
		}
	case "team_members":
		resets = map[string]Cell{"availability": Text("offline"), "current_task_id": {Null: true}, "runtime_task_id": {Null: true}}
	case "team_events", "team_tasks":
		resets = map[string]Cell{"redis_stream_id": {Null: true}}
	}
	columns := make(map[string]Column, len(target.Columns))
	for _, column := range target.Columns {
		columns[column.Name] = column
		if _, ok := resets[column.Name]; ok {
			out.Columns = append(out.Columns, column)
		} else if !hasColumn(source, column.Name) && !column.Nullable && column.Default == nil && !generatedColumn(column.Extra) {
			return Table{}, ErrSchema
		}
	}
	for _, column := range out.Columns {
		dest, ok := columns[column.Name]
		if !ok || dest.Type != column.Type || generatedColumn(dest.Extra) {
			return Table{}, ErrSchema
		}
	}
	for field := range resets {
		if !hasColumn(out, field) {
			return Table{}, ErrSchema
		}
	}
	for _, archived := range source.Rows {
		row := cloneRow(archived)
		for field, value := range resets {
			row[field] = value
		}
		teamID := row["team_id"].String()
		if source.Name == "teams" {
			teamID = row["id"].String()
		}
		placement := byID[teamID]
		if placement == nil {
			return Table{}, ErrTeamScope
		}
		if source.Name == "teams" {
			row["redis_url_secret_name"], row["team_token_secret_name"] = Text(placement.Secret), Text(placement.Secret)
			row["shared_pvc_name"], row["shared_pvc_namespace"], row["storage_class"] =
				Text(placement.SharedClaim), Text(placement.SharedNamespace), Text(placement.SharedClass)
		}
		if source.Name == "team_members" && row["status"].String() != "deleted" {
			row["status"] = Text("offline")
		}
		if source.Name == "team_tasks" && !row["created_by"].Null &&
			row["created_by"].String() != strconv.FormatInt(placement.Scope.UserID, 10) {
			row["created_by"] = Cell{Null: true}
		}
		if source.Name == "team_work_items" &&
			!slices.Contains([]string{"succeeded", "failed", "cancelled", "skipped", "superseded"}, row["status"].String()) {
			row["status"] = Text("cancelled")
		}
		if source.Name == "team_workflow_phases" &&
			!slices.Contains([]string{"done", "completed", "failed", "cancelled", "skipped", "superseded"}, row["status"].String()) {
			row["status"] = Text("cancelled")
		}
		for _, column := range out.Columns {
			if row[column.Name].Null && !columns[column.Name].Nullable {
				return Table{}, ErrSchema
			}
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}
