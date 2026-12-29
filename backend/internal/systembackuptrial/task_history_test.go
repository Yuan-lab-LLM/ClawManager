package systembackuptrial

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	staging "clawreef/internal/systembackuptrial/envelope"
	domain "clawreef/internal/systembackuptrial/records"
	"clawreef/internal/systembackuptrial/workspace"
	"github.com/gin-gonic/gin"
)

// Sealed artifacts are read-only. Simulate replacement by the directory
// owner without requiring write access to the original file or changing its mode.
func replaceTrialArtifact(t *testing.T, root *os.Root, name string, data []byte) {
	t.Helper()
	info, err := root.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(name+".replacement", data, info.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename(name+".replacement", name); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryArchiveStatus(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	s := New(func(name string) string {
		if name == "SYSTEM_BACKUP_TRIAL_READ_DIR" {
			return dir
		}
		return ""
	})
	s.instanceProfile = &trialEnvironment{Side: "source"}
	id := strings.Repeat("1", 32)
	entry := historyEntry{ID: id}
	if got := s.archiveState(t.Context(), entry, false); got != "unavailable" {
		t.Fatal(got)
	}
	r, err := staging.SealFile(t.Context(), root, binding(id).Path, taskKey(make([]byte, 32), id), binding(id), func(w io.Writer) error { _, err := io.WriteString(w, "content"); return err })
	if err != nil {
		t.Fatal(err)
	}
	entry.Digest = r.SHA256
	raw, _ := json.Marshal(artifact{Receipt: r})
	if err := root.WriteFile(id+".receipt", raw, 0600); err != nil {
		t.Fatal(err)
	}
	if got := s.archiveState(t.Context(), entry, false); got != "present" {
		t.Fatal(got)
	}
	if got := s.archiveState(t.Context(), entry, true); got != "verified" {
		t.Fatal(got)
	}
	replaceTrialArtifact(t, root, r.Name, make([]byte, r.Size))
	if got := s.archiveState(t.Context(), entry, true); got != "changed" {
		t.Fatal(got)
	}
	if err := root.Remove(r.Name); err != nil {
		t.Fatal(err)
	}
	if got := s.archiveState(t.Context(), entry, false); got != "unavailable" {
		t.Fatal(got)
	}
}

func TestReviewOwnershipAndContent(t *testing.T) {
	s := &Service{runtimeResult: []runtimeRestoreInstance{{ID: 11, UserID: 7, WorkspacePath: "/workspace"}, {ID: 12, UserID: 8, Sessions: []runtimeRestoreSession{{ID: "a"}}}}}
	if !s.canReview(7, false, 11, "workspace") || !s.canReview(7, true, 12, "history") {
		t.Fatal("missing authorized review")
	}
	if s.canReview(7, false, 12, "history") || s.canReview(7, true, 11, "history") || s.canReview(7, true, 13, "workspace") || s.canReview(7, true, 12, "other") {
		t.Fatal("unexpected authorization")
	}
}

func TestHistoryOmitsContentAndCredentials(t *testing.T) {
	task := Task{Actor: 13, Stage: "capture", selection: &backupSelection{HistorySHA256: "private-value"}, expectedCiphertextSHA256: "private-value", placement: "private-value"}
	raw, err := json.Marshal(historySummary(task))
	if err != nil || strings.Contains(string(raw), "private-value") || !strings.Contains(string(raw), "actor_id") {
		t.Fatal(string(raw), err)
	}
}

func TestTrialHistoryMySQL(t *testing.T) {
	dsn := os.Getenv("TRIAL_HISTORY_TEST_DSN")
	if dsn == "" {
		t.Skip("requires disposable trial history MySQL")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	raw, err := os.ReadFile("../db/migrations/126_trial_backup_history.sql")
	if err != nil {
		t.Fatal(err)
	}
	// Temporary tables hide any existing names and disappear on connection close.
	for _, stmt := range strings.Split(string(raw), ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := db.Exec(strings.Replace(stmt, "CREATE TABLE IF NOT EXISTS", "CREATE TEMPORARY TABLE", 1)); err != nil {
			t.Fatal(err)
		}
	}
	service := func() *Service {
		return &Service{db: db, instanceProfile: &trialEnvironment{Side: "source", Source: trialPlacement{Namespace: "test"}}, runtimeResultID: strings.Repeat("a", 64)}
	}
	s := service()
	for i := 1; i <= 11; i++ {
		task := Task{placement: s.placementID(), ID: fmt.Sprintf("%032x", i), Status: "running", Kind: "backup", Started: int64(i)}
		if err := s.record(task); err != nil {
			t.Fatal(err)
		}
		if i < 11 {
			task.Status = "failed"
			task.Finished = int64(i + 1)
			if err := s.record(task); err != nil {
				t.Fatal(err)
			}
		}
	}
	s = service()
	list := func(page string, want int, more bool) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/history?page="+page, nil)
		s.history(c)
		var got struct {
			Items []historyEntry
			More  bool
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.Items) != want || got.More != more {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		if want == 10 && (got.Items[0].Status != "unknown" || got.Items[1].Status != "failed") {
			t.Fatal(got)
		}
	}
	list("1", 10, true)
	list("2", 1, false)
	id := fmt.Sprintf("%032x", 10)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Params = gin.Params{{Key: "id", Value: id}}
	c.Request = httptest.NewRequest("PUT", "/history/"+id, strings.NewReader(`{"name":" 每周 ","notes":"确认"}`))
	s.editHistory(c)
	entry, _, _, ok := s.historyItem(c)
	if !ok || entry.Name != "每周" || entry.Notes != "确认" {
		t.Fatalf("edit failed: %+v", entry)
	}
	s.instanceProfile.Source.Namespace = "another"
	list("1", 0, false)
	ctx := t.Context()
	backup := strings.Repeat("b", 32)
	for _, u := range []int{7, 7, 8} {
		if err := s.saveReview(ctx, backup, u, 22, "workspace", true); err != nil {
			t.Fatal(err)
		}
	}
	s = service()
	check := func(all bool, want int) {
		got, err := s.reviews(ctx, backup, 7, all)
		if err != nil || len(got) != want {
			t.Fatal(got, err)
		}
	}
	check(false, 1)
	check(true, 2)
	if err := s.saveReview(ctx, backup, 7, 22, "workspace", false); err != nil {
		t.Fatal(err)
	}
	check(false, 0)
	check(true, 1)
	s.runtimeResultID = strings.Repeat("c", 64)
	check(true, 0)

	// Exercise the JSON lease and retry against the real MySQL history schema.
	s.env = func(string) string { return "" }
	p := *s.instanceProfile
	p.Source.OffsiteSecret = "offsite"
	queuedID := newID()
	queued := Task{ID: queuedID, BackupID: queuedID, placement: profilePlacementID(p), Kind: "backup", Status: "succeeded", Readback: true, Started: 12, Finished: 13,
		Offsite: &offsiteCopy{Status: "pending", Binding: offsiteBinding(p)}}
	if err := s.record(queued); err != nil {
		t.Fatal(err)
	}
	if err := s.copyNext(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	var saved []byte
	var recorded historyEntry
	if err := db.QueryRow("SELECT summary FROM trial_backup_history WHERE task_id=?", queuedID).Scan(&saved); err != nil ||
		json.Unmarshal(saved, &recorded) != nil || recorded.Status != "succeeded" || recorded.Offsite == nil || recorded.Offsite.Status != "failed" || recorded.Offsite.RetryAfter <= 0 {
		t.Fatalf("missing durable offsite retry: %v", err)
	}
}

func TestPreviewLinkedRowsAndLimits(t *testing.T) {
	table := domain.Table{Name: "users"}
	for i := 1; i <= 16; i++ {
		table.Rows = append(table.Rows, domain.Row{"id": domain.Text(fmt.Sprint(i))})
	}
	snapshot := domain.Snapshot{Tables: []domain.Table{table, {Name: "instances", Rows: []domain.Row{{"id": domain.Text("71")}, {"id": domain.Text("72")}}}}}
	var all, selected scopePreview
	all.summarize(snapshot, nil)
	selected.summarize(snapshot, &domain.TrialScope{UserIDs: []int64{1}, Instances: []domain.TrialInstanceChoice{{ID: 71, UserID: 1}}})
	if all.Counts["users"] != 16 || len(all.Linked) != 0 || selected.Linked["users"] != 15 || len(selected.LinkedIDs["users"]) != 10 || selected.LinkedIDs["users"][0] != 2 || selected.Linked["instances"] != 1 || selected.LinkedIDs["instances"][0] != 72 {
		t.Fatal(all, selected)
	}
}

func TestRestoreWorkspaceVerificationHasIndependentProgress(t *testing.T) {
	s := &Service{}
	task := Task{Status: "running"}
	write := s.restoreWorkspacePass(&task, "restore_workspace_files", 2, func(string, io.Reader) error { return nil })
	for _, path := range []string{"instance-8", "instance-9"} {
		if err := write(path, nil); err != nil {
			t.Fatal(err)
		}
	}
	if s.task.Progress.Completed != 2 {
		t.Fatal(s.task.Progress)
	}
	verify := s.restoreWorkspacePass(&task, "verify_workspace_files", 2, func(path string, _ io.Reader) error {
		if path == "instance-9" {
			return errReadback
		}
		return nil
	})
	if s.task.Stage != "verify_workspace_files" || s.task.Progress.Completed != 0 || s.task.Progress.Total != 2 {
		t.Fatal(s.task)
	}
	if err := verify("instance-8", nil); err != nil {
		t.Fatal(err)
	}
	if err := verify("instance-9", nil); err != errReadback || task.Progress.Completed != 1 || task.Progress.Instance != "9" {
		t.Fatal(task.Progress, err)
	}
}

func TestWorkspaceProgressIsPerTask(t *testing.T) {
	s := &Service{}
	task := Task{}
	progress := s.workspaceProgress(&task, 2)
	progress("hermes/user-1/instance-8", nil)
	if task.Progress.Instance != "8" || task.Progress.Completed != 0 {
		t.Fatal(task.Progress)
	}
	progress("", &workspace.Report{Files: 3, Bytes: 50})
	progress("hermes/user-1/instance-9", nil)
	if s.task.Progress.Instance != "" || task.Progress.Instance != "9" {
		t.Fatal(task.Progress)
	}
	progress("", &workspace.Report{Files: 4, Bytes: 100})
	if s.task.Progress.Completed != 2 || s.task.Progress.Entries != 7 || s.task.Progress.Bytes != 150 || s.task.Progress.Instance != "" {
		t.Fatal(s.task.Progress)
	}
}

func TestRetryAndArchiveOwnership(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("key", []byte(strings.Repeat("a", 64)), 0600); err != nil {
		t.Fatal(err)
	}
	s := New(func(name string) string {
		switch name {
		case "SYSTEM_BACKUP_TRIAL_KEY_FILE":
			return dir + "/key"
		case "SYSTEM_BACKUP_TRIAL_WORKSPACE_FILES_TARGET_ROOT":
			return dir
		}
		return ""
	})
	p := trialEnvironment{Side: "target", Source: trialPlacement{LiteSiteSnapshotUID: "s"}}
	if s.runtimeAdmitted(p) {
		t.Fatal("empty site")
	}
	if root.WriteFile(runtimeAdmissionFile, []byte("proof"), 0600) != nil || !s.runtimeAdmitted(p) {
		t.Fatal("unprotected site")
	}
	id := newID()
	task := Task{ID: id, placement: "source", retryRequest: []byte(`{"mode":"selected","user_ids":[11]}`), retryProfile: retryFingerprint(p)}
	payload, err := s.sealRetry(task)
	if err != nil || strings.Contains(string(payload), "selected") {
		t.Fatal(err)
	}
	a, err := s.retryCipher(id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := a.Open(nil, nil, payload, []byte(task.placement+task.retryProfile))
	if err != nil || string(raw) != string(task.retryRequest) {
		t.Fatal(err)
	}
	if _, err := a.Open(nil, nil, payload, []byte("another"+task.retryProfile)); err == nil {
		t.Fatal("replay outside placement")
	}
	r, err := staging.SealFile(t.Context(), root, binding(id).Path, make([]byte, 32), binding(id), func(w io.Writer) error { _, err := io.WriteString(w, "demo"); return err })
	if err != nil {
		t.Fatal(err)
	}
	receipt, _ := json.Marshal(artifact{Receipt: r})
	if err := root.WriteFile(id+".receipt", receipt, 0600); err != nil {
		t.Fatal(err)
	}
	store := storage{reader: root, writer: root}
	e := historyEntry{ID: id, Digest: strings.Repeat("0", 64)}
	if store.removeArchive(t.Context(), e) == nil {
		t.Fatal("wrong digest")
	}
	if _, err := root.Lstat(r.Name); err != nil {
		t.Fatal(err)
	}
	e.Digest = r.SHA256
	for range 2 {
		if err := store.removeArchive(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{r.Name, id + ".receipt"} {
		if _, err := root.Lstat(name); !os.IsNotExist(err) {
			t.Fatal(name, err)
		}
	}
	if !s.runtimeAdmitted(p) {
		t.Fatal("unrelated proof removed")
	}
}
