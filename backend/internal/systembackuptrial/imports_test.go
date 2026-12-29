package systembackuptrial

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	staging "clawreef/internal/systembackuptrial/envelope"
	"clawreef/internal/utils"
	"github.com/gin-gonic/gin"
)

type inventoryFixture struct {
	scheduleFixture
	placement, protected string
	check                []driver.Value
	unresolved           bool
}

func (f *inventoryFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *inventoryFixture) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if len(args) != 1 || args[0].Value != f.placement {
		return nil, errors.New("wrong placement")
	}
	if strings.Contains(q, "FROM trial_import_checks") {
		return &scheduleRow{make([]string, 4), f.check}, nil
	}
	if strings.Contains(q, "SELECT EXISTS") {
		return &scheduleRow{[]string{"running"}, []driver.Value{f.unresolved}}, nil
	}
	var values []driver.Value
	if f.protected != "" {
		raw, _ := json.Marshal(historyEntry{Kind: "restore", BackupID: f.protected, Status: "succeeded", Finished: 123})
		values = []driver.Value{raw}
	}
	return &scheduleRow{[]string{"summary"}, values}, nil
}
func (f *inventoryFixture) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(q, "INSERT INTO trial_import_checks") && args[0].Value == f.placement {
		f.check = []driver.Value{args[1].Value, args[2].Value, args[3].Value, args[4].Value}
	}
	return driver.RowsAffected(1), nil
}

func TestImportInventoryAndRemoval(t *testing.T) {
	const secret = "inventory-tests"
	t.Setenv("JWT_SECRET", secret)
	s, p, _ := trialEnvironmentFixture(t)
	f := &inventoryFixture{placement: profilePlacementID(p)}
	s.db = sql.OpenDB(f)
	defer s.db.Close()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	socketDir, err := os.MkdirTemp("", "ti")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(socketDir)
	socket := filepath.Join(socketDir, "import.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: artifactImporter(root, p)}
	go srv.Serve(ln)
	defer srv.Close()
	env := s.env
	s.env = func(k string) string {
		switch k {
		case "SYSTEM_BACKUP_TRIAL_READ_DIR":
			return dir
		case "SYSTEM_BACKUP_TRIAL_IMPORT_SOCKET":
			return socket
		}
		return env(k)
	}
	id := strings.Repeat("a", 32)
	bundle, receipt, _ := deliveryFixture(t, p, id, "trial data")
	if _, err := receiveDelivery(t.Context(), root, p, bytes.NewReader(bundle)); err != nil {
		t.Fatal(err)
	}
	item := inspectImport(root, p, id)
	if item.State != "pending" || item.Revision == "" || item.Digest != receipt.SHA256 {
		t.Fatal(item)
	}
	r := gin.New()
	s.Register(r.Group("/api/v1"), trialTestUsers{})
	request := func(user int, method, path, rev string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/admin/system-backup/trial/imports"+path, nil)
		if user > 0 {
			token, err := utils.GenerateToken(utils.TokenClaims{UserID: user, TokenType: "access"}, secret, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if rev != "" {
			req.Header.Set("If-Match", "\""+rev+"\"")
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d want %d", method, path, rec.Code, want)
		}
		return rec.Body.Bytes()
	}
	path := "/" + id
	request(0, "GET", "", "", 401)
	request(2, "DELETE", path, item.Revision, 403)
	request(1, "GET", "?filter=bad", "", 400)
	request(1, "GET", "?page=0", "", 400)
	request(1, "DELETE", path, "", 400)
	request(1, "DELETE", path, strings.Repeat("0", 64), 409)
	s.task = &Task{Status: "running"}
	request(1, "DELETE", path, item.Revision, 409)
	s.task = nil
	request(1, "POST", path+"/verify", item.Revision, 200)
	f.protected = id
	var got importList
	if err := json.Unmarshal(request(1, "GET", "?filter=verified&q=AAAA", "", 200), &got); err != nil || got.Total != 1 || got.Matched != 1 || got.Verified != 1 || !got.Items[0].Protected || got.LastMS != 123 {
		t.Fatal(got, err)
	}
	request(1, "DELETE", path, item.Revision, 409)
	f.protected = ""
	// A stale page must not authorize deletion after a new archive appears,
	// even when its original digest no longer matches the local copy.
	base := s.env
	profile := p
	const uid = "11111111-2222-4333-8444-555555555555"
	profile.Target.RuntimeActivation = &trialRuntimeDeployment{UID: uid}
	s.instanceProfile = &profile
	file := filepath.Join(t.TempDir(), "index.json")
	s.env = func(k string) string {
		if k == "SYSTEM_BACKUP_TRIAL_ARCHIVE_INDEX_FILE" {
			return file
		}
		return base(k)
	}
	a := archiveSnapshot{Revision: "prev", Backup: id, Run: strings.Repeat("1", 64), Archived: 1, Digest: strings.Repeat("0", 64)}
	b := a
	b.Revision, b.Run = "prev2", strings.Repeat("2", 64)
	raw, _ := json.Marshal(archiveInventory{p.Target.Namespace, uid, p.Target.ArtifactClaim, 3, []archiveSnapshot{a, b}})
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	request(1, "DELETE", path, item.Revision, 409)
	var linked importList
	if err := json.Unmarshal(request(1, "GET", "", "", 200), &linked); err != nil || len(linked.Items) != 1 || !linked.Items[0].Protected || linked.Items[0].Archives != 2 || linked.ProtectionUnknown {
		t.Fatal(linked, err)
	}
	if err := os.WriteFile(file, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	var unavailable importList
	if err := json.Unmarshal(request(1, "GET", "", "", 200), &unavailable); err != nil || !unavailable.ProtectionUnknown || unavailable.CanDelete || len(unavailable.Items) != 1 {
		t.Fatal(unavailable, err)
	}
	request(1, "DELETE", path, item.Revision, 409)
	s.env = base
	s.instanceProfile = &p
	f.unresolved = true
	request(1, "DELETE", path, item.Revision, 409)
	f.unresolved = false
	if err := root.Chtimes(receipt.Name, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	request(1, "DELETE", path, item.Revision, 409)
	if err := json.Unmarshal(request(1, "GET", "?filter=pending", "", 200), &got); err != nil || got.Verified != 0 || got.Matched != 1 {
		t.Fatal(got, err)
	}
	request(1, "DELETE", path, got.Items[0].Revision, 204)
	for _, name := range []string{id + ".receipt", receipt.Name} {
		if _, err := root.Stat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(name, err)
		}
	}
	p.Side = "source"
	s.instanceProfile = &p
	request(1, "GET", "", "", 404)
}

func TestImportedLiteRequiresBothPayloads(t *testing.T) {
	_, p, _ := trialEnvironmentFixture(t)
	p.Source.LiteSiteSnapshotUID = "33333333-2222-4333-8444-555555555555"
	id := strings.Repeat("1", 32)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	bundle, receipt, _ := deliveryFixture(t, p, id, "data")
	_, err = receiveDelivery(t.Context(), root, p, bytes.NewReader(bundle))
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := (storage{reader: root}).metadataBytes(id)
	if err != nil || a.Receipt.SHA256 != receipt.SHA256 {
		t.Fatal(err)
	}
	lite, err := staging.SealFile(t.Context(), root, liteBinding(id).Path, taskKey(make([]byte, 32), id), liteBinding(id), func(w io.Writer) error { _, err := io.WriteString(w, "workspace"); return err })
	if err != nil {
		t.Fatal(err)
	}
	a.Lite = &lite
	raw, _ := json.Marshal(a)
	if err := root.WriteFile(id+".receipt", raw, 0600); err != nil {
		t.Fatal(err)
	}
	copy := inspectImport(root, p, id)
	if !copy.Lite || copy.check(t.Context(), root) != nil {
		t.Fatal(copy)
	}
	if err := root.WriteFile(lite.Name, make([]byte, lite.Size), 0600); err != nil {
		t.Fatal(err)
	}
	copy = inspectImport(root, p, id)
	if copy.check(t.Context(), root) == nil {
		t.Fatal("modified Lite payload passed")
	}
	req := httptest.NewRequest("DELETE", "/delivery/"+id, nil)
	req.Header.Set("If-Match", "\""+copy.Revision+"\"")
	rec := httptest.NewRecorder()
	artifactImporter(root, p).ServeHTTP(rec, req)
	if rec.Code != 409 {
		t.Fatal(rec.Code)
	}
	if _, err := root.Stat(receipt.Name); err != nil {
		t.Fatal(err)
	}
	if err := root.Remove(lite.Name); err != nil {
		t.Fatal(err)
	}
	if v := inspectImport(root, p, id); v.State != "incomplete" || v.Revision != "" {
		t.Fatal(v)
	}
}

func TestInventoryPagination(t *testing.T) {
	var out importList
	for i := 0; i < 12; i++ {
		out.Items = append(out.Items, importedBackup{Stamp: int64(i), State: "pending"})
	}
	out.paginate("", "pending", 99)
	if out.Page != 2 || out.Matched != 12 || len(out.Items) != 2 || out.Items[0].Stamp != 1 {
		t.Fatal(out)
	}
	out.paginate("", "issues", 1)
	if out.Matched != 0 || out.Items == nil {
		t.Fatal(out)
	}
}
