package systembackuptrial

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strconv"
	"testing"

	domain "clawreef/internal/systembackuptrial/records"
)

func TestSkillHubPackageRestoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	data := []byte("fixture skill archive")
	hash := trialSkillObjectSHA(data)
	row := domain.Row{
		"id": domain.Text("7"), "archive_hash": domain.Text(hash),
		"object_key": domain.Text("discovered/21/example/content.zip"), "size_bytes": domain.Text(strconv.Itoa(len(data))),
	}
	snapshot := domain.Snapshot{Tables: []domain.Table{{Name: "skill_blobs", Rows: []domain.Row{row}}}}
	service := New(func(string) string { return "" })
	service.SetSkillHubSource(func(_ context.Context, key string, limit int64) ([]byte, error) {
		if key != "discovered/21/example/content.zip" || limit != int64(len(data)) {
			t.Fatalf("unexpected source read %q, %d", key, limit)
		}
		return bytes.Clone(data), nil
	})
	packed, descriptor, err := service.captureSkillHubPackages(ctx, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	bundle := restoredArtifact{snapshot: snapshot, manifest: manifest{SkillHub: descriptor}, skillHub: packed}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	key := trialSkillObjectKey(hash)
	if row["object_key"].String() != key {
		t.Fatal("the archive did not replace the source storage key")
	}
	for _, publish := range []bool{true, true, false} {
		if err := restoreSkillHubFiles(ctx, root, bundle, publish); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.WriteFile(key, bytes.Repeat([]byte{'x'}, len(data)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoreSkillHubFiles(ctx, root, bundle, true); !errors.Is(err, errSkillHubTarget) {
		t.Fatalf("expected existing conflicting data to be rejected, got %v", err)
	}
	if file, err := root.ReadFile(key); err != nil || !bytes.Equal(file, bytes.Repeat([]byte{'x'}, len(data))) {
		t.Fatal("restore modified an existing file with a different digest")
	}
	packed[0] ^= 1
	if err := verifySkillHubSection(snapshot, descriptor, packed); !errors.Is(err, errReadback) {
		t.Fatalf("changed package was accepted: %v", err)
	}
}

func TestSkillHubRejectsMissingAndUnscopedPackages(t *testing.T) {
	data := []byte("archive")
	row := domain.Row{"archive_hash": domain.Text(trialSkillObjectSHA(data)), "object_key": domain.Text("observability/another.zip"),
		"size_bytes": domain.Text(strconv.Itoa(len(data)))}
	snapshot := domain.Snapshot{Tables: []domain.Table{{Name: "skill_blobs", Rows: []domain.Row{row}}}}
	service := New(func(string) string { return "" })
	calls := 0
	service.SetSkillHubSource(func(context.Context, string, int64) ([]byte, error) {
		calls++
		return nil, os.ErrNotExist
	})
	if _, _, err := service.captureSkillHubPackages(context.Background(), snapshot); !errors.Is(err, errSkillHubPackages) || calls != 0 {
		t.Fatalf("unscoped key reached the object reader: %v", err)
	}
	row["object_key"] = domain.Text("1/tool/archive.zip")
	if _, _, err := service.captureSkillHubPackages(context.Background(), snapshot); !errors.Is(err, errSkillHubPackages) || calls != 1 {
		t.Fatalf("missing package was not rejected: %v", err)
	}
	if err := verifySkillHubSection(snapshot, nil, nil); !errors.Is(err, errReadback) {
		t.Fatalf("missing package section was not rejected: %v", err)
	}
}
