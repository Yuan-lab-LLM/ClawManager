package systembackuptrial

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	staging "clawreef/internal/systembackuptrial/envelope"
	domain "clawreef/internal/systembackuptrial/records"
)

func TestSharedWorkspaceEstimate(t *testing.T) {
	ws := &workspaceManifest{workspaceFileReceipt: workspaceFileReceipt{Bytes: 91}}
	team := teamBackupManifest{workspaceFileReceipt: workspaceFileReceipt{Bytes: 33}}
	if sharedWorkspaceEstimate(manifest{Workspace: ws, HermesPro: &historySourceBinding{}}) != nil || sharedWorkspaceEstimate(manifest{}) != nil {
		t.Fatal("estimated data outside shared workspace")
	}
	m := manifest{Contents: []instanceContentManifest{{Workspace: ws}, {Pro: true, Workspace: ws}}}
	if got := sharedWorkspaceEstimate(m); got == nil || got.Reference != 91 || got.LiteArchive {
		t.Fatalf("mixed volumes: %+v", got)
	}
	m = manifest{Lite: &staging.Receipt{Size: 123}, Teams: []teamBackupManifest{team, team}}
	got := sharedWorkspaceEstimate(m)
	if got == nil || got.Reference != 189 || !got.LiteArchive || got.Available != nil {
		t.Fatalf("lite: %+v", got)
	}
	if got := sharedWorkspaceEstimate(manifest{Team: &team}); got == nil || got.Reference != 33 {
		t.Fatalf("team: %+v", got)
	}
}

func TestRestoreChecksPersistFinalFailure(t *testing.T) {
	s := &Service{}
	task := Task{Kind: "restore", Status: "running"}
	if err := s.verifyPart(&task, "workspace_files", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	err := s.finishRestore(context.Background(), &task, nil, domain.DrillTarget{}, restoredArtifact{}, domain.Placement{}, nil)
	if err == nil || task.Stage != "verify_database" {
		t.Fatalf("missing database reader did not fail final check: %v", err)
	}
	task.Status = "failed"
	data, err := json.Marshal(historySummary(task))
	if err != nil {
		t.Fatal(err)
	}
	var got historyEntry
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Checks, []restoreCheck{{Kind: "workspace_files", Passed: true}, {Kind: "database", Passed: false}}) {
		t.Fatalf("checks: %+v", got.Checks)
	}
	if len(s.task.Checks) != 1 {
		t.Fatal("published running state was modified")
	}
}
