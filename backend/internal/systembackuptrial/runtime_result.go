package systembackuptrial

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"path"
	"strconv"
	"strings"

	"clawreef/internal/middleware"
	"clawreef/internal/repository"
	domain "clawreef/internal/systembackuptrial/records"
	"github.com/gin-gonic/gin"
)

type runtimeRestoreInstance struct {
	ID               int                     `json:"instance_id"`
	UserID           int                     `json:"-"`
	Name             string                  `json:"name"`
	Runtime          string                  `json:"runtime"`
	Mode             string                  `json:"mode"`
	SiteWorkspace    bool                    `json:"site_workspace,omitempty"`
	WorkspacePath    string                  `json:"workspace_path,omitempty"`
	WorkspaceEntries int64                   `json:"workspace_entries,omitempty"`
	Sessions         []runtimeRestoreSession `json:"sessions,omitempty"`
}

type runtimeRestoreSession struct {
	ID          string `json:"id"`
	Title       string `json:"title,omitempty"`
	ParentID    string `json:"parent_id,omitempty"`
	NativePath  string `json:"native_path,omitempty"`
	ProjectPath string `json:"project_path,omitempty"`
	Agent       string `json:"agent,omitempty"`
}

type runtimeRestoreTeam struct {
	ID     int    `json:"team_id"`
	UserID int    `json:"-"`
	Name   string `json:"name"`
}

// The result is reconstructed from the admitted artifact, including on restart.
// It contains navigation metadata only, with no transcripts or access tokens.
func (s *Service) RegisterRuntimeResult(api *gin.RouterGroup, users repository.UserRepository, backupID string) {
	s.registerAcceptance(api, users, backupID)
	api.GET("/trial-runtime/archive-ready", s.archiveReady)
	s.registerReprepare(trialAdminGroup(api, users), backupID, s.checkReprepareIdle)
	api.GET("/trial-runtime/result", middleware.Auth(), middleware.SetUserInfo(users), func(c *gin.Context) {
		user := middleware.GetCurrentUser(c)
		if user == nil || !user.IsActive {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		visible := make([]runtimeRestoreInstance, 0, len(s.runtimeResult))
		for _, instance := range s.runtimeResult {
			if instance.UserID == user.ID || user.Role == "admin" {
				visible = append(visible, instance)
			}
		}
		c.Header("Cache-Control", "no-store")
		result := gin.H{"backup_id": backupID, "restore_run_id": s.runtimeResultID, "instances": visible}
		if s.runtimeTeam != nil && s.runtimeTeam.UserID == user.ID {
			result["team"] = s.runtimeTeam
		}
		var teams []runtimeRestoreTeam
		for _, team := range s.runtimeTeams {
			if team.UserID == user.ID {
				teams = append(teams, team)
			}
		}
		if len(teams) != 0 {
			result["teams"] = teams
		}
		if s.runtimeAIGateway && user.Role == "admin" {
			result["ai_gateway"] = true
		}
		if s.runtimeResources && user.Role == "admin" {
			result["resources"] = true
		}
		if s.runtimeSkillHubPath != "" {
			result["skill_hub"] = true
		}
		if s.db != nil {
			checks, err := s.reviews(c.Request.Context(), backupID, user.ID, false)
			if err != nil {
				result["checks_unavailable"] = true
			} else {
				result["checks"] = checks
			}
		}
		c.JSON(http.StatusOK, result)
	})
}

func (s *Service) describeRuntimeResult(bundle restoredArtifact, items instanceRestoreContents) []runtimeRestoreInstance {
	teamInstances := domain.TrialTeamInstanceIDs(bundle.snapshot)
	byID := make(map[int]instanceRestoreContent, len(items))
	for _, item := range items {
		byID[item.descriptor.InstanceID] = item
	}
	profile, _ := s.environmentProfile()
	var result []runtimeRestoreInstance
	for _, table := range bundle.snapshot.Tables {
		if table.Name != "instances" {
			continue
		}
		for _, row := range table.Rows {
			if teamInstances[row["id"].String()] {
				continue
			}
			id, _ := strconv.Atoi(row["id"].String())
			userID, _ := strconv.Atoi(row["user_id"].String())
			instance := runtimeRestoreInstance{SiteWorkspace: bundle.manifest.Lite != nil, ID: id, UserID: userID, Name: row["name"].String(),
				Runtime: row["type"].String(), Mode: row["instance_mode"].String()}
			if id <= 0 || userID <= 0 {
				continue
			}
			if item, ok := byID[id]; ok {
				instance.addResultContent(item.descriptor.single(), item.history, item.worker.instanceProfile.Source.NativeHistory)
			} else {
				m := bundle.manifest
				if _, h := m.historySection(); h != nil && (h.InstanceID != id || h.UserID != userID) {
					m.Hermes, m.NativeHistory = nil, nil
				}
				if m.Workspace != nil && (m.Workspace.InstanceID != id || m.Workspace.UserID != userID) {
					m.Workspace = nil
				}
				instance.addResultContent(m, bundle.history, profile.Source.NativeHistory)
			}
			result = append(result, instance)
		}
	}
	return result
}

func (r *runtimeRestoreInstance) addResultContent(m manifest, raw []byte, placement *trialNativePlacement) {
	if m.Workspace != nil {
		friendly := m.Workspace.RelativeDir
		if r.Mode == "pro" {
			friendly = strings.TrimPrefix(friendly, "home/")
		}
		r.WorkspacePath, r.WorkspaceEntries = friendly, m.Workspace.Entries
	}
	runtime, section := m.historySection()
	if section == nil {
		return
	}
	var history struct {
		Sessions []struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			ParentID string `json:"parent_session_id"`
			Agent    string `json:"agent"`
			Info     struct {
				ID, Title, ParentID string
				Location            struct{ Directory string }
			} `json:"info"`
			Header struct {
				ID, Title, ParentSession, CWD string
			} `json:"header"`
		} `json:"sessions"`
	}
	if json.Unmarshal(raw, &history) != nil || len(history.Sessions) != section.Sessions {
		return
	}
	for _, entry := range history.Sessions {
		item := runtimeRestoreSession{ID: entry.ID, Title: entry.Title, ParentID: entry.ParentID}
		switch runtime {
		case "opencode":
			item = runtimeRestoreSession{ID: entry.Info.ID, Title: entry.Info.Title, ParentID: entry.Info.ParentID}
			if placement != nil {
				item.ProjectPath = restoredProjectPath(m.NativeHistory.SourceRoot, placement.TargetProjectRoot, entry.Info.Location.Directory)
			}
			if r.Mode == "lite" && item.ProjectPath != "" && openCodeSessionID.MatchString(item.ID) {
				item.NativePath = "/" + base64.RawURLEncoding.EncodeToString([]byte(item.ProjectPath)) + "/session/" + item.ID
			}
		case "openclaw":
			item.Agent = entry.Agent
		case "deepseek-harness":
			item = runtimeRestoreSession{ID: entry.Header.ID, Title: entry.Header.Title, ParentID: entry.Header.ParentSession}
			if placement != nil {
				item.ProjectPath = restoredProjectPath(m.NativeHistory.SourceRoot, placement.TargetProjectRoot, entry.Header.CWD)
			}
		}
		if item.ID != "" {
			r.Sessions = append(r.Sessions, item)
		}
	}
}

func restoredProjectPath(source, target, directory string) string {
	if !validNativeProjectRoot(source) || !validNativeProjectRoot(target) || !validNativeHistoryPath(directory) ||
		(directory != source && !strings.HasPrefix(directory, source+"/")) {
		return ""
	}
	return path.Join(target, strings.TrimPrefix(directory, source))
}
