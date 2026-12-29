package systembackuptrial

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestTrialTeamMemberWorkspaceProofSurvivesPublication(t *testing.T) {
	ctx := context.Background()
	volume, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer volume.Close()
	if err := volume.Mkdir("staged", 0755); err != nil {
		t.Fatal(err)
	}
	stage, err := volume.OpenRoot("staged")
	if err != nil {
		t.Fatal(err)
	}
	if err := stage.WriteFile("AGENTS.md", []byte("leader"), 0644); err != nil {
		t.Fatal(err)
	}
	target := trialTeamTarget{identityKey: []byte("fixture")}
	proof, err := target.identityProof(ctx, stage, "member")
	if err != nil {
		t.Fatal(err)
	}
	if err := stage.WriteFile(trialTeamIdentityMarker, proof, 0600); err != nil {
		t.Fatal(err)
	}
	if err := stage.Close(); err != nil {
		t.Fatal(err)
	}
	if err := volume.Rename("staged", "member"); err != nil {
		t.Fatal(err)
	}
	if err := target.verifyMemberWorkspace(ctx, volume, "member"); err != nil {
		t.Fatalf("proof failed after publication: %v", err)
	}
	if err := volume.WriteFile("member/AGENTS.md", []byte("edited"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := target.verifyMemberWorkspace(ctx, volume, "member"); !errors.Is(err, errTeamResources) {
		t.Fatalf("modified member workspace accepted: %v", err)
	}
}
