package systembackuptrial

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"clawreef/internal/utils"
	"github.com/gin-gonic/gin"
)

func TestArchiveHistoryScopeAndOriginalImport(t *testing.T) {
	const secret = "archive-history-test"
	t.Setenv("JWT_SECRET", secret)
	s, p, _ := trialEnvironmentFixture(t)
	const uid = "11111111-2222-4333-8444-555555555555"
	p.Target.RuntimeActivation = &trialRuntimeDeployment{UID: uid}
	s.instanceProfile = &p
	dir := t.TempDir()
	file := filepath.Join(t.TempDir(), "index.json")
	env := s.env
	s.env = func(k string) string {
		switch k {
		case "SYSTEM_BACKUP_TRIAL_READ_DIR":
			return dir
		case "SYSTEM_BACKUP_TRIAL_ARCHIVE_INDEX_FILE":
			return file
		}
		return env(k)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	id := strings.Repeat("a", 32)
	bundle, receipt, _ := deliveryFixture(t, p, id, "archive")
	if _, err := receiveDelivery(t.Context(), root, p, bytes.NewReader(bundle)); err != nil {
		t.Fatal(err)
	}
	a := archiveSnapshot{Revision: "first", Backup: id, Archived: 1, Run: strings.Repeat("1", 64), Digest: receipt.SHA256}
	b := a
	b.Revision, b.Archived, b.Run, b.Digest = "second", 2, strings.Repeat("2", 64), strings.Repeat("3", 64)
	idx := archiveInventory{p.Target.Namespace, uid, p.Target.ArtifactClaim, 3, []archiveSnapshot{a, b}}
	r := gin.New()
	s.Register(r.Group("/api/v1"), trialTestUsers{})
	request := func(user, want int) []archiveSnapshot {
		t.Helper()
		data, err := json.Marshal(idx)
		if err != nil || os.WriteFile(file, data, 0600) != nil {
			t.Fatal("write index")
		}
		req := httptest.NewRequest("GET", "/api/v1/admin/system-backup/trial/archives", nil)
		if user > 0 {
			token, err := utils.GenerateToken(utils.TokenClaims{UserID: user, TokenType: "access"}, secret, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("got %d want %d", rec.Code, want)
		}
		if want != 200 {
			return nil
		}
		var out archiveInventory
		if json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.DeploymentUID != "" || out.Captured != 3 || len(out.Items) != 2 {
			t.Fatal(rec.Body.String())
		}
		return out.Items
	}
	request(0, 401)
	request(2, 403)
	if got := request(1, 200); got[0].Revision != "second" || got[0].Digest != "" || got[1].Digest != receipt.SHA256 {
		t.Fatal(got)
	}
	exerciseResume(t, s, r, p, a, secret)
	exerciseCleanup(t, s, r, p, a, secret, root, receipt.Name)
	if err := root.Remove(id + ".receipt"); err != nil {
		t.Fatal(err)
	}
	if got := request(1, 200); got[1].Digest != "" {
		t.Fatal(got)
	}
	idx.Items[1].Run = a.Run
	request(1, 503)
	idx.Items[1] = b
	idx.DeploymentUID = "22222222-2222-4333-8444-555555555555"
	request(1, 503)
	idx.DeploymentUID = uid
	idx.Items[1].Revision = p.Revision
	request(1, 503)
	p.Side = "source"
	request(1, 404)
}

func TestArchiveCatalogMerge(t *testing.T) {
	s, p, _ := trialEnvironmentFixture(t)
	const uid = "11111111-2222-4333-8444-555555555555"
	p.Target.RuntimeActivation = &trialRuntimeDeployment{UID: uid}
	file := filepath.Join(t.TempDir(), "index.json")
	a := archiveSnapshot{Revision: "one", Run: strings.Repeat("1", 64), Backup: strings.Repeat("a", 32), Archived: 9, WorkspaceBytes: 23}
	data, _ := json.Marshal(archiveInventory{p.Target.Namespace, uid, p.Target.ArtifactClaim, 10, []archiveSnapshot{a}})
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	a.Pending = true
	a.WorkspaceBytes = 0
	a.Archived = 8
	b := a
	b.Run, b.Revision = strings.Repeat("2", 64), "two"
	index := archiveInventory{p.Target.Namespace, uid, p.Target.ArtifactClaim, 16, []archiveSnapshot{a, b}}
	s.env = func(k string) string {
		switch k {
		case additionsEnv:
			raw, _ := json.Marshal(index)
			return string(raw)
		case "SYSTEM_BACKUP_TRIAL_ARCHIVE_INDEX_FILE":
			return file
		}
		return ""
	}
	got, err := s.archiveCatalog(p)
	if err != nil || len(got.Items) != 2 || got.Items[0].Pending || got.Items[0].WorkspaceBytes != 23 || !got.Items[1].Pending {
		t.Fatal(got, err)
	}
	index.Items[0].Archived = 12
	got, err = s.archiveCatalog(p)
	if err != nil || len(got.Items) != 2 || !got.Items[0].Pending || got.Items[0].WorkspaceBytes != 0 {
		t.Fatal(got, err)
	}
	index.Items[0].Backup = b.Run[:32]
	if _, err := s.archiveReferences(p); err == nil {
		t.Fatal("conflicting identity")
	}
	index.Items[0] = a
	index.ArtifactClaim = "other"
	if _, err := s.archiveReferences(p); err == nil {
		t.Fatal("foreign volume")
	}
}
