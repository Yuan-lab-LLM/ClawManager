package systembackuptrial

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	domain "clawreef/internal/systembackuptrial/records"
	"github.com/gin-gonic/gin"
)

func TestReadBackupSelection(t *testing.T) {
	for _, test := range []struct {
		name, body, mode string
		invalid          bool
		teamID           int64
		teamIDs          []int64
		gateway          bool
		skillHub         bool
		resources        bool
	}{
		{name: "original quick backup"},
		{name: "explicit all", body: `{"mode":"all"}`, mode: "all"},
		{name: "all with registered team", body: `{"mode":"all","team_id":101}`, mode: "all", teamID: 101},
		{name: "team and selected records", body: `{"mode":"selected","team_id":101,"user_ids":[7],"instances":[{"id":202,"user_id":20}]}`, mode: "selected", teamID: 101},
		{name: "team only", body: `{"mode":"selected","team_id":101}`, mode: "selected", teamID: 101},
		{name: "select multiple teams", body: `{"mode":"selected","team_ids":[101,103]}`, mode: "selected", teamIDs: []int64{101, 103}},
		{name: "all registered teams", body: `{"mode":"all","team_ids":[101,102,103,104]}`, mode: "all", teamIDs: []int64{101, 102, 103, 104}},
		{name: "reject duplicate teams", body: `{"mode":"selected","team_ids":[101,101]}`, invalid: true},
		{name: "more than four registered teams", body: `{"mode":"selected","team_ids":[101,102,103,104,105]}`, mode: "selected", teamIDs: []int64{101, 102, 103, 104, 105}},
		{name: "reject mixed team selection formats", body: `{"mode":"selected","team_id":101,"team_ids":[102]}`, invalid: true},
		{name: "AI Gateway only", body: `{"mode":"selected","ai_gateway":true}`, mode: "selected", gateway: true},
		{name: "AI Gateway with team and accounts", body: `{"mode":"selected","ai_gateway":true,"team_id":101,"user_ids":[7]}`, mode: "selected", teamID: 101, gateway: true},
		{name: "AI Gateway in registered full scope", body: `{"mode":"all","ai_gateway":true}`, mode: "all", gateway: true},
		{name: "Skill Hub only", body: `{"mode":"selected","skill_hub":true}`, mode: "selected", skillHub: true},
		{name: "Skill Hub with AI Gateway and team", body: `{"mode":"all","skill_hub":true,"ai_gateway":true,"team_id":101}`, mode: "all", teamID: 101, gateway: true, skillHub: true},
		{name: "platform resources only", body: `{"mode":"selected","resources":true}`, mode: "selected", resources: true},
		{name: "platform resources combined", body: `{"mode":"all","resources":true,"skill_hub":true,"ai_gateway":true,"team_id":101}`, mode: "all", teamID: 101, gateway: true, skillHub: true, resources: true},
		{name: "unchecked AI Gateway without other content", body: `{"mode":"selected","ai_gateway":false}`, invalid: true},
		{name: "negative team", body: `{"mode":"all","team_id":-1}`, invalid: true},
		{name: "live Hermes selection", body: `{"mode":"all","hermes_sessions":{"user_id":20,"instance_id":202,"session_ids":["child"]}}`, mode: "all"},
		{name: "native session and workspace", body: `{"mode":"all","native_sessions":{"runtime":"opencode","user_id":20,"instance_id":202,"session_ids":["ses_child"]},"workspace_directory":{"user_id":20,"instance_id":202,"relative_dir":"projects/alpha"}}`, mode: "all"},
		{name: "DeepSeek Harness session selection", body: `{"mode":"all","native_sessions":{"runtime":"deepseek-harness","user_id":20,"instance_id":202,"session_ids":["session-child"]}}`, mode: "all"},
		{name: "invalid DeepSeek Harness session ID", body: `{"mode":"all","native_sessions":{"runtime":"deepseek-harness","user_id":20,"instance_id":202,"session_ids":["project/child"]}}`, invalid: true},
		{name: "unregistered native type", body: `{"mode":"all","native_sessions":{"runtime":"workbuddy","user_id":20,"instance_id":202,"session_ids":["child"]}}`, invalid: true},
		{name: "native ID outside native shape", body: `{"mode":"all","native_sessions":{"runtime":"opencode","user_id":20,"instance_id":202,"session_ids":["child"]}}`, invalid: true},
		{name: "mixed native and Hermes", body: `{"mode":"all","native_sessions":{"runtime":"opencode","user_id":20,"instance_id":202,"session_ids":["ses_child"]},"hermes_sessions":{"user_id":20,"instance_id":202,"session_ids":["child"]}}`, invalid: true},
		{name: "workspace directory", body: `{"mode":"all","workspace_directory":{"user_id":20,"instance_id":202,"relative_dir":"projects/alpha"}}`, mode: "all"},
		{name: "mixed instances in one backup", body: `{"mode":"all","instance_contents":[{"runtime":"opencode","user_id":20,"instance_id":202,"session_ids":["ses_child"]},{"runtime":"hermes","user_id":20,"instance_id":203,"session_ids":["child"],"relative_dir":"home/workspace"}]}`, mode: "all"},
		{name: "ambiguous ownership in mixed backup", body: `{"mode":"all","instance_contents":[{"runtime":"hermes","user_id":20,"instance_id":202,"session_ids":["same"]},{"runtime":"hermes","user_id":21,"instance_id":202,"session_ids":["same"]}]}`, invalid: true},
		{name: "reject combining legacy and mixed selection", body: `{"mode":"all","hermes_sessions":{"user_id":20,"instance_id":202,"session_ids":["legacy"]},"instance_contents":[{"runtime":"hermes","user_id":20,"instance_id":203,"relative_dir":"home/workspace"}]}`, invalid: true},
		{name: "unsafe workspace directory", body: `{"mode":"all","workspace_directory":{"user_id":20,"instance_id":202,"relative_dir":"projects/../alpha"}}`, invalid: true},
		{name: "mixed workspace modes", body: `{"mode":"all","workspace_selection_sha256":"` + strings.Repeat("a", 64) + `","workspace_directory":{"user_id":20,"instance_id":202,"relative_dir":"projects/alpha"}}`, invalid: true},
		{name: "duplicate Hermes selection", body: `{"mode":"all","hermes_sessions":{"user_id":20,"instance_id":202,"session_ids":["child","child"]}}`, invalid: true},
		{name: "mixed Hermes modes", body: `{"mode":"all","hermes_history_sha256":"` + strings.Repeat("a", 64) + `","hermes_sessions":{"user_id":20,"instance_id":202,"session_ids":["child"]}}`, invalid: true},
		{name: "selected owner", body: `{"mode":"selected","instances":[{"id":202,"user_id":20}]}`, mode: "selected"},
		{name: "empty scope", body: `{"mode":"selected"}`, invalid: true},
		{name: "empty object", body: `{}`, invalid: true},
		{name: "all with a filter", body: `{"mode":"all","user_ids":[20]}`, invalid: true},
		{name: "duplicate instance", body: `{"mode":"selected","instances":[{"id":202,"user_id":20},{"id":202,"user_id":30}]}`, invalid: true},
		{name: "unknown field", body: `{"mode":"all","directory":"anything"}`, invalid: true},
		{name: "invalid digest", body: `{"mode":"all","hermes_history_sha256":"invalid"}`, invalid: true},
		{name: "trailing object", body: `{"mode":"all"}{}`, invalid: true},
		{name: "oversize", body: `{"mode":"all"}` + strings.Repeat(" ", 64<<10), invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/backups", strings.NewReader(test.body))
			selection, err := readBackupSelection(c)
			if test.invalid {
				if err == nil || selection != nil {
					t.Fatal("invalid request was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if test.mode == "" && selection != nil || test.mode != "" && (selection == nil || selection.Mode != test.mode) {
				t.Fatalf("unexpected backup selection %v", selection)
			}
			if selection != nil && selection.TeamID != test.teamID {
				t.Fatalf("unexpected team id %d", selection.TeamID)
			}
			if selection != nil && !slices.Equal(selection.TeamIDs, test.teamIDs) {
				t.Fatalf("unexpected team IDs %v", selection.TeamIDs)
			}
			if selection != nil && selection.AIGateway != test.gateway {
				t.Fatalf("unexpected AI Gateway selection %v", selection.AIGateway)
			}
			if selection != nil && selection.SkillHub != test.skillHub {
				t.Fatalf("unexpected Skill Hub selection %v", selection.SkillHub)
			}
			if selection != nil && selection.Resources != test.resources {
				t.Fatalf("unexpected platform resources selection %v", selection.Resources)
			}
		})
	}
}

func TestReadLiteSelectionAtSiteScale(t *testing.T) {
	request := backupSelection{Mode: "selected", LiteSite: true}
	for i := int64(1); i <= 1050; i++ {
		request.UserIDs = append(request.UserIDs, i)
	}
	for i := int64(1); i <= 4100; i++ {
		request.Instances = append(request.Instances, domain.TrialInstanceChoice{ID: i, UserID: 1 + (i-1)%1050})
	}
	parse := func(selection backupSelection) (*backupSelection, error) {
		t.Helper()
		body, err := json.Marshal(selection)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/backups", strings.NewReader(string(body)))
		return readBackupSelection(c)
	}
	got, err := parse(request)
	if err != nil || got == nil || !got.LiteSite || !slices.Equal(got.UserIDs, request.UserIDs) ||
		!slices.Equal(got.Instances, request.Instances) {
		t.Fatalf("large Lite selection was not preserved: %v", err)
	}
	legacy := request
	legacy.LiteSite = false
	if _, err := parse(legacy); err == nil {
		t.Fatal("large selection accepted outside the Lite workspace scope")
	}
	withTeam := request
	withTeam.TeamIDs = []int64{101, 102, 103, 104, 105}
	withTeam.SkillHub, withTeam.AIGateway, withTeam.Resources = true, true, true
	if got, err := parse(withTeam); err != nil || !slices.Equal(got.TeamIDs, withTeam.TeamIDs) ||
		!got.SkillHub || !got.AIGateway || !got.Resources {
		t.Fatalf("combined large selection: %v", err)
	}
	for i := len(request.Instances); i <= domain.MaxTrialLiteSelection; i++ {
		request.Instances = append(request.Instances, domain.TrialInstanceChoice{ID: int64(i + 1), UserID: 1})
	}
	if _, err := parse(request); err == nil {
		t.Fatal("Lite selection over the per-kind limit was accepted")
	}
}
