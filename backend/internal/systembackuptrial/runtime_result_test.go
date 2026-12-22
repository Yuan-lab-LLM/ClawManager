package systembackuptrial

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestRuntimeResultPreservesOpenCodeChildLocation(t *testing.T) {
	instance := runtimeRestoreInstance{Runtime: "opencode", Mode: "lite"}
	m := manifest{NativeHistory: &nativeHistoryManifest{Runtime: "opencode", SourceRoot: "/source/project",
		historyManifest: historyManifest{historyReceipt: historyReceipt{Sessions: 2}}}}
	instance.addResultContent(m, []byte(`{"sessions":[
		{"info":{"id":"ses_parent","title":"Parent","location":{"directory":"/source/project"}}},
		{"info":{"id":"ses_child","title":"Child","parentID":"ses_parent","location":{"directory":"/source/project/nested"}}}
	]}`), &trialNativePlacement{TargetProjectRoot: "/target/work/tree"})
	if len(instance.Sessions) != 2 {
		t.Fatalf("got %d sessions, want 2", len(instance.Sessions))
	}
	child := instance.Sessions[1]
	encoded, leaf, found := strings.Cut(strings.TrimPrefix(child.NativePath, "/"), "/session/")
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || !found || child.Title != "Child" || leaf != "ses_child" || child.ParentID != "ses_parent" || string(decoded) != "/target/work/tree/nested" || child.ProjectPath != string(decoded) {
		t.Fatalf("wrong child navigation metadata: %+v (directory %q, error %v)", child, decoded, err)
	}
	if got := restoredProjectPath("/source/project", "/target/tree", "/source/project-other"); got != "" {
		t.Fatalf("out-of-scope path accepted: %s", got)
	}
}

func TestRuntimeResultKeepsDesktopProjectAndOpenClawAgent(t *testing.T) {
	for _, fixture := range []struct {
		runtime, session, project, agent string
	}{
		{"deepseek-harness", `{"header":{"id":"dsh-1","title":"History","cwd":"/source/project/nested"}}`, "/config/workspace/project/nested", ""},
		{"opencode", `{"info":{"id":"ses_1","location":{"directory":"/source/project"}}}`, "/config/workspace/project", ""},
		{"openclaw", `{"id":"work:session-1","title":"History","agent":"work"}`, "", "work"},
	} {
		instance := runtimeRestoreInstance{Runtime: fixture.runtime, Mode: "pro"}
		m := manifest{NativeHistory: &nativeHistoryManifest{Runtime: fixture.runtime, SourceRoot: "/source/project",
			historyManifest: historyManifest{historyReceipt: historyReceipt{Sessions: 1}}}}
		instance.addResultContent(m, []byte(`{"sessions":[`+fixture.session+`]}`), &trialNativePlacement{TargetProjectRoot: "/config/workspace/project"})
		if len(instance.Sessions) != 1 || instance.Sessions[0].ProjectPath != fixture.project ||
			instance.Sessions[0].Agent != fixture.agent || instance.Sessions[0].NativePath != "" {
			t.Errorf("%s restore navigation metadata: %+v", fixture.runtime, instance.Sessions)
		}
	}
}

func TestRuntimeResultUsesDesktopWorkspacePath(t *testing.T) {
	instance := runtimeRestoreInstance{Runtime: "opencode", Mode: "pro"}
	instance.addResultContent(manifest{Workspace: &workspaceManifest{
		workspaceSelection:   workspaceSelection{RelativeDir: "home/workspace/project"},
		workspaceFileReceipt: workspaceFileReceipt{Entries: 12},
	}}, nil, nil)
	if instance.WorkspacePath != "workspace/project" || instance.WorkspaceEntries != 12 {
		t.Fatalf("wrong workspace navigation metadata: %+v", instance)
	}
}
