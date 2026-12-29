package systembackuptrial

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	domain "clawreef/internal/systembackuptrial/records"
	"github.com/gin-gonic/gin"
)

func (s *Service) handleBackupRequest(preview bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		selection, err := readBackupSelection(c)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_backup_scope"})
			return
		}
		environment := s.environment(c.Request.Context(), false)
		if selection != nil && environment.Profile == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"code": "trial_environment_source"})
			return
		}
		if missing := environment.missing("source"); missing != "" {
			c.JSON(http.StatusServiceUnavailable, Readiness{Missing: []string{missing}})
			return
		}
		task := Task{selection: selection, RetryOf: c.GetString("trialRetryOf"), LiveWorkspace: c.GetBool("trialLiveWorkspace")}
		if selection != nil {
			task.retryRequest, _ = json.Marshal(selection)
			task.retryProfile = retryFingerprint(*environment.Profile)
			if task.RetryOf != "" && task.retryProfile != c.GetString("trialRetryProfile") {
				c.AbortWithStatus(http.StatusConflict)
				return
			}
			source := environment.Profile.Source
			var teamID int64
			if source.TeamBackup != nil {
				teamID = source.TeamBackup.ID
			}
			var registeredTeams []int64
			for _, team := range source.TeamBackups {
				registeredTeams = append(registeredTeams, team.ID)
			}
			for _, id := range selection.TeamIDs {
				if !slices.Contains(registeredTeams, id) {
					c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_backup_scope"})
					return
				}
			}
			if (selection.LiteSite && source.LiteSiteSnapshotUID == "") ||
				(selection.TeamID != 0 && selection.TeamID != teamID) || (selection.AIGateway && !source.AIGatewayBackup) ||
				(selection.SkillHub && !source.SkillHubBackup) || (selection.Resources && !source.ResourcesBackup) {
				c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_backup_scope"})
				return
			}
			if selection.Mode == "all" {
				selection.TeamID = teamID
				selection.TeamIDs = registeredTeams
				selection.AIGateway = source.AIGatewayBackup
				selection.SkillHub = source.SkillHubBackup
				selection.Resources = source.ResourcesBackup
			}
			selection.openClawConfig = selection.SkillHub && source.OpenClawConfigBackup
			selection.siteSettings = selection.Resources && source.SiteSettingsBackup
		}
		if !preview {
			if missing := s.backupReadiness(c.Request.Context()); len(missing) != 0 {
				c.JSON(http.StatusServiceUnavailable, Readiness{Missing: missing})
				return
			}
		}
		if selection != nil {
			task.BackupMode = selection.Mode
		}
		if !preview {
			s.start(c, task, s.backup)
			return
		}
		if selection == nil {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		c.Header("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(c.Request.Context(), 45*time.Second)
		defer cancel()
		result, err := s.previewBackup(ctx, task, *environment.Profile)
		if err != nil {
			result.Blocker = category(err)
		}
		c.JSON(http.StatusOK, result)
	}
}

type scopePreview struct {
	Counts         map[string]int     `json:"counts,omitempty"`
	Totals         map[string]int     `json:"totals,omitempty"`
	Linked         map[string]int     `json:"linked,omitempty"`
	LinkedIDs      map[string][]int64 `json:"linked_ids,omitempty"`
	MissingTeams   []int64            `json:"missing_teams,omitempty"`
	ExcludedProIDs []int64            `json:"excluded_pro_ids,omitempty"`
	ExcludedPro    int                `json:"excluded_pro,omitempty"`
	Lite           bool               `json:"lite_site"`
	Blocker        string             `json:"blocker,omitempty"`
}

func (s *Service) previewBackup(ctx context.Context, task Task, profile trialEnvironment) (out scopePreview, err error) {
	source, database, err := s.database("SOURCE")
	if err != nil {
		return out, err
	}
	defer source.Close()
	q := task.selection
	var selected *domain.TrialScope
	if q.Mode == "selected" {
		selected = &q.TrialScope
	}
	catalogs := domain.TrialCatalogContent{AIGateway: q.AIGateway, SkillHub: q.SkillHub, Resources: q.Resources, OpenClawConfig: q.openClawConfig, SiteSettings: q.siteSettings}
	pro, err := s.selectedProWorkspace(q)
	if err != nil {
		return out, err
	}
	_, claims, err := s.prepareInstanceCaptures(q)
	if err != nil {
		return out, err
	}
	uuid := s.value("SOURCE_UUID")
	var snapshot domain.Snapshot
	out.Lite = profile.Source.LiteSiteSnapshotUID != "" && (selected == nil || q.LiteSite)
	if out.Lite {
		ids := q.TeamIDs
		if q.TeamID != 0 {
			ids = []int64{q.TeamID}
		}
		_, capture := liteCapture(ctx, source, database, uuid, profile, ids, selected, catalogs)
		snapshot, _, err = capture()
	} else {
		snapshot, _, err = s.captureBackupRecords(ctx, &task, source, database, uuid, selected, catalogs, claims, pro, true)
	}
	if errors.Is(err, domain.ErrUnregisteredTeam) {
		// Only show IDs from the same CM scope as the blocking check.
		if rows, e := source.QueryContext(ctx, "SELECT id FROM teams WHERE resource_scope='cm' AND owner IS NULL AND status<>'deleted' ORDER BY id"); e == nil {
			defer rows.Close()
			for rows.Next() && len(out.MissingTeams) < 10 {
				var id int64
				if rows.Scan(&id) != nil {
					break
				}
				if !slices.ContainsFunc(profile.Source.teamSources(), func(t teamBackupSource) bool { return t.ID == id }) {
					out.MissingTeams = append(out.MissingTeams, id)
				}
			}
		}
	}
	if err != nil {
		return out, err
	}
	out.summarize(snapshot, selected)
	// The inventory is advisory. Do not broaden the read-only account's grants.
	var users, instances, pros int
	if source.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM users), COUNT(*), COUNT(CASE WHEN instance_mode='pro' THEN 1 END) FROM instances").Scan(&users, &instances, &pros) == nil {
		out.Totals = map[string]int{"users": users, "instances": instances}
		if out.Lite {
			out.ExcludedPro = pros
			if pros > 0 {
				if rows, e := source.QueryContext(ctx, "SELECT id FROM instances WHERE instance_mode='pro' ORDER BY id LIMIT 10"); e == nil {
					for rows.Next() {
						var id int64
						if rows.Scan(&id) != nil {
							break
						}
						out.ExcludedProIDs = append(out.ExcludedProIDs, id)
					}
					rows.Close()
				}
			}
		}
	}
	if out.Lite || len(profile.Source.teamSources()) > 0 {
		var teams int
		if source.QueryRowContext(ctx, "SELECT COUNT(*) FROM teams WHERE resource_scope='cm' AND owner IS NULL AND status<>'deleted'").Scan(&teams) == nil && out.Totals != nil {
			out.Totals["teams"] = teams
		}
	}
	return out, nil
}

func (out *scopePreview) summarize(snapshot domain.Snapshot, selected *domain.TrialScope) {
	out.Counts = counts(snapshot)
	if selected != nil {
		out.LinkedIDs = map[string][]int64{}
		for _, table := range snapshot.Tables {
			if table.Name != "instances" && table.Name != "users" {
				continue
			}
			explicit := map[int64]bool{}
			if table.Name == "users" {
				for _, id := range selected.UserIDs {
					explicit[id] = true
				}
			} else {
				for _, v := range selected.Instances {
					explicit[v.ID] = true
				}
			}
			for _, row := range table.Rows {
				id, _ := strconv.ParseInt(row["id"].String(), 10, 64)
				if id > 0 && !explicit[id] {
					out.LinkedIDs[table.Name] = append(out.LinkedIDs[table.Name], id)
				}
				if len(out.LinkedIDs[table.Name]) >= 10 {
					break
				}
			}
		}
		out.Linked = map[string]int{"users": max(0, out.Counts["users"]-len(selected.UserIDs)), "instances": max(0, out.Counts["instances"]-len(selected.Instances))}
	}
}
