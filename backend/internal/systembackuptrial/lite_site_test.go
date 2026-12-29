package systembackuptrial

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"clawreef/internal/models"
	staging "clawreef/internal/systembackuptrial/envelope"
	domain "clawreef/internal/systembackuptrial/records"
)

func TestLiteTeamMemberWorkspaceKeepsSessionsAndRebuildsIdentity(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("member workspace ownership is restored on Linux")
	}
	ctx := context.Background()
	source, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	const location = "openclaw/user-1/instance-7"
	for _, dir := range []string{"home/.openclaw/agents/main/sessions", "home/.openclaw/workspace", "home/.openclaw-redis-team", "home/.openclaw/npm/node_modules"} {
		if err := source.MkdirAll(location+"/"+dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	const imageLink = location + "/home/.openclaw/npm/node_modules/openclaw"
	const imagePath = "/usr/local/lib/node_modules/openclaw"
	if err := source.Symlink(imagePath, imageLink); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"home/.openclaw/agents/main/sessions/session.jsonl": "portable session",
		"home/.openclaw/workspace/AGENTS.md":                "user guidance",
		"home/.openclaw-redis-team/config":                  "source runtime credentials",
	}
	for path, content := range files {
		if err := source.WriteFile(location+"/"+path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	instance := 7
	member := &liteTeamMember{
		target: trialTeamTarget{lite: true, identityKey: []byte("fixture-key"),
			team: models.Team{ID: 4, UserID: 1, Name: "Fixture", SharedMountPath: "/team"}, roster: `{"team_id":4}`},
		member: models.TeamMember{InstanceID: &instance, RuntimeType: "openclaw", MemberKey: "lead", Role: "leader"},
	}
	var archive bytes.Buffer
	paths := []string{location}
	if err := writeLiteWorkspaces(ctx, &archive, source, paths, map[string]bool{"7": true}); err != nil {
		t.Fatal(err)
	}
	if err := walkLiteWorkspaces(ctx, bytes.NewReader(archive.Bytes()), paths, func(path string, r io.Reader) error {
		return verifyLiveInstance(ctx, source, path, r, map[string]bool{"7": true})
	}); err != nil {
		t.Fatal(err)
	}
	restore := func() error {
		return walkLiteWorkspaces(ctx, bytes.NewReader(archive.Bytes()), paths, func(path string, r io.Reader) error {
			return writeLiteWorkspace(ctx, target, path, r, member)
		})
	}
	for range 2 {
		if err := restore(); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"home/.openclaw/agents/main/sessions/session.jsonl", "home/.openclaw/workspace/AGENTS.md"} {
		actual, err := target.ReadFile(location + "/" + path)
		if err != nil || !strings.Contains(string(actual), files[path]) {
			t.Fatalf("restored %s: %q, %v", path, actual, err)
		}
	}
	if _, err := target.Lstat(location + "/home/.openclaw-redis-team"); !os.IsNotExist(err) {
		t.Fatalf("source runtime credentials appeared in the target: %v", err)
	}
	if got, err := target.Readlink(imageLink); err != nil || got != imagePath {
		t.Fatalf("image link: %q, %v", got, err)
	}
	if err := target.WriteFile(location+"/home/.openclaw/agents/main/sessions/session.jsonl", []byte("changed"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := restore(); err == nil {
		t.Fatal("retry accepted a changed member session")
	}
}

func TestLiteWorkspaceInventoryAtSiteScale(t *testing.T) {
	table := domain.Table{Name: "instances"}
	for i := 1; i <= 4100; i++ {
		table.Rows = append(table.Rows, domain.Row{
			"id": domain.Text(fmt.Sprint(i)), "user_id": domain.Text(fmt.Sprint(1 + (i-1)%1050)),
			"type": domain.Text("hermes"), "instance_mode": domain.Text("lite"), "owner": {Null: true},
		})
	}
	snapshot := domain.Snapshot{Tables: []domain.Table{table}}
	paths, err := liteWorkspacePaths(snapshot)
	if err != nil || len(paths) != 4100 || paths[4099] != "hermes/user-950/instance-4100" {
		t.Fatalf("Lite inventory: %d %v", len(paths), err)
	}
	t.Run("one workspace stream", func(t *testing.T) {
		ctx := context.Background()
		source, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer source.Close()
		for _, location := range paths {
			if err := source.MkdirAll(location+"/home", 0755); err != nil {
				t.Fatal(err)
			}
			if err := source.WriteFile(location+"/home/session", []byte(location), 0644); err != nil {
				t.Fatal(err)
			}
		}
		archive, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer archive.Close()
		id := strings.Repeat("b", 32)
		binding := liteBinding(id)
		master := []byte(strings.Repeat("k", 32))
		key := taskKey(master, binding.EnvelopeID)
		defer clear(key)
		receipt, err := staging.SealFile(ctx, archive, binding.Path, key, binding, func(w io.Writer) error {
			return writeLiteWorkspaces(ctx, w, source, paths, nil)
		})
		if err != nil {
			t.Fatal(err)
		}
		target, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer target.Close()
		if err := consumeLiteWorkspaces(ctx, storage{reader: archive}, id, receipt, master, paths, func(location string, r io.Reader) error {
			return writeLiteWorkspace(ctx, target, location, r, nil)
		}); err != nil {
			t.Fatal(err)
		}
		for _, location := range paths {
			got, err := target.ReadFile(location + "/home/session")
			if err != nil || string(got) != location {
				t.Fatalf("restored %s: %q %v", location, got, err)
			}
		}
	})
	table.Rows[0]["instance_mode"] = domain.Text("pro")
	if _, err := liteWorkspacePaths(snapshot); err == nil {
		t.Fatal("a Pro instance was accepted by a Lite archive")
	}
}

func TestProbeLiteParents(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux workspace publication")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	paths := []string{"hermes/user-1/instance-2", "hermes/user-1/instance-3", "opencode/user-4/instance-5"}
	if err := root.MkdirAll(paths[0], 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(paths[0]+"/existing", []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := probeLiteParents(t.Context(), root, paths); err != nil {
		t.Fatal(err)
	}
	if b, err := root.ReadFile(paths[0] + "/existing"); err != nil || string(b) != "keep" {
		t.Fatal("modified existing workspace")
	}
	for _, dir := range []string{".", "hermes/user-1"} {
		items, err := os.ReadDir(filepath.Join(root.Name(), dir))
		if err != nil || len(items) != 1 {
			t.Fatal("publication probe left files", dir, err)
		}
	}
	if err := root.Symlink("hermes", "opencode"); err != nil {
		t.Fatal(err)
	}
	if err := probeLiteParents(t.Context(), root, paths); err == nil {
		t.Fatal("unsafe publication parent accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if probeLiteParents(ctx, root, paths) != context.Canceled {
		t.Fatal("cancellation ignored")
	}
}

func TestLiteWorkspaceStreamingRestoreAndRetry(t *testing.T) {
	ctx := context.Background()
	source, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	paths := []string{"hermes/user-1/instance-20", "openclaw/user-2/instance-21", "deepseek-harness/user-2/instance-22"}
	for _, location := range paths {
		if err := source.MkdirAll(location+"/home", 0755); err != nil {
			t.Fatal(err)
		}
		if err := source.WriteFile(location+"/home/session.json", []byte(location), 0644); err != nil {
			t.Fatal(err)
		}
	}
	modules := paths[2] + "/home/.dsh/profiles/node_modules/@deepseek-ai"
	if err := source.MkdirAll(modules, 0755); err != nil {
		t.Fatal(err)
	}
	const imagePackage = "/usr/local/lib/node_modules/@deepseek-ai/dsh"
	if err := source.Symlink(imagePackage, modules+"/dsh"); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := writeLiteWorkspaces(ctx, &archive, source, paths, nil); err != nil {
		t.Fatal(err)
	}
	if err := walkLiteWorkspaces(ctx, bytes.NewReader(archive.Bytes()), paths, checkLiteWorkspaceArchive); err != nil {
		t.Fatal(err)
	}
	restore := func(r io.Reader) error {
		return walkLiteWorkspaces(ctx, r, paths, func(location string, r io.Reader) error {
			return writeLiteWorkspace(ctx, target, location, r, nil)
		})
	}
	for range 2 {
		if err := restore(bytes.NewReader(archive.Bytes())); err != nil {
			t.Fatal(err)
		}
	}
	if link, err := target.Readlink(modules + "/dsh"); err != nil || link != imagePackage {
		t.Fatalf("DeepSeek image package link: %q %v", link, err)
	}
	want := paths[1]
	if got, err := target.ReadFile(want + "/home/session.json"); err != nil || string(got) != want {
		t.Fatalf("restored session: %q %v", got, err)
	}
	if err := restore(io.MultiReader(bytes.NewReader(archive.Bytes()), strings.NewReader("trailing data"))); err == nil {
		t.Fatal("unexpected archive suffix was accepted")
	}
	if err := target.WriteFile(want+"/home/session.json", []byte("changed"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := restore(bytes.NewReader(archive.Bytes())); err == nil {
		t.Fatal("retry accepted a modified workspace")
	}
}

func TestLiteRestoreProofPublicationAndRetry(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("workspace proof publication uses Linux atomic rename")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	proof := runtimeAdmissionProof([]byte("fixture"), "backup", "digest", "db", "server", "target", "class", "lite")
	for range 2 {
		if err := publishLiteRestoreProof(context.Background(), root, proof); err != nil {
			t.Fatal(err)
		}
	}
	if present, err := readRuntimeProof(root, liteRestoreProof, proof); err != nil || !present {
		t.Fatalf("published workspace proof: present=%t err=%v", present, err)
	}
	mismatch := bytes.Clone(proof)
	mismatch[0] ^= 1
	if err := publishLiteRestoreProof(context.Background(), root, mismatch); err == nil {
		t.Fatal("a retry replaced the proof for an existing restore")
	}
}

func TestLiteSiteDeliverySingleFileRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	id := strings.Repeat("a", 32)
	metadata := []byte("sealed metadata")
	files := []byte("sealed Lite workspaces")
	index, err := staging.WriteUnpublishedFile(ctx, dir, binding(id).Path, func(w io.Writer) error {
		_, err := w.Write(metadata)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := staging.WriteUnpublishedFile(ctx, dir, liteBinding(id).Path, func(w io.Writer) error {
		_, err := w.Write(files)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(artifact{Receipt: index, Lite: &receipt})
	if err != nil {
		t.Fatal(err)
	}
	profile := trialEnvironment{Source: trialPlacement{LiteSiteSnapshotUID: "abc"}}
	handoff := newDeliveryHandoff(profile, id, index.SHA256)
	var delivery bytes.Buffer
	err = writeDelivery(&delivery, handoff, index, raw, bytes.NewReader(metadata), deliveryPart{receipt, bytes.NewReader(files)})
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if got, err := receiveDelivery(ctx, root, profile, bytes.NewReader(delivery.Bytes())); err != nil || got != handoff {
		t.Fatalf("import: %+v %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(root.Name(), receipt.Name)); err != nil || !bytes.Equal(got, files) {
		t.Fatalf("workspace part: %q %v", got, err)
	}
	s := New(func(string) string { return root.Name() })
	e := historyEntry{Bytes: index.Size + receipt.Size, Digest: index.SHA256, LiteDigest: receipt.SHA256}
	var streamed bytes.Buffer
	if err := s.streamDelivery(ctx, profile, id, &e, func(size int64, write func(io.Writer) error) error {
		if size != int64(delivery.Len()) {
			t.Fatalf("unexpected Lite tar length %d", size)
		}
		return write(&streamed)
	}); err != nil || !bytes.Equal(delivery.Bytes(), streamed.Bytes()) {
		t.Fatalf("streamed Lite delivery mismatch: %v", err)
	}
	bad := bytes.Replace(bytes.Clone(delivery.Bytes()), files, []byte("corrupt Lite workspace"), 1)
	if _, err := receiveDelivery(ctx, root, profile, bytes.NewReader(bad)); err == nil {
		t.Fatal("import accepted a corrupt workspace part")
	}
	profile.Source.LiteSiteSnapshotUID = ""
	if _, err := receiveDelivery(ctx, root, profile, bytes.NewReader(delivery.Bytes())); err == nil {
		t.Fatal("import accepted an unregistered Lite delivery")
	}
}
