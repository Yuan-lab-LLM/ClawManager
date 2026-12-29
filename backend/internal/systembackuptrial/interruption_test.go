package systembackuptrial

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

type checkpointFixture struct {
	scheduleFixture
	raw, payload []byte
}

func (f *checkpointFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *checkpointFixture) ExecContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Result, error) {
	f.raw = bytes.Clone(args[3].Value.([]byte))
	f.payload, _ = args[4].Value.([]byte)
	return driver.RowsAffected(1), nil
}
func (f *checkpointFixture) QueryContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	return &scheduleRow{[]string{"summary", "retry_payload"}, []driver.Value{f.raw, f.payload}}, nil
}

func TestInterruptedCheckpoint(t *testing.T) {
	s, p, _ := trialEnvironmentFixture(t)
	p.Side = "source"
	s.instanceProfile = &p
	f := &checkpointFixture{}
	s.db = sql.OpenDB(f)
	defer s.db.Close()
	task := Task{ID: newID(), Kind: "backup", Status: "running", placement: profilePlacementID(p), retryPayload: []byte("sealed-scope")}
	record := func() historyEntry {
		t.Helper()
		if err := s.record(task); err != nil {
			t.Fatal(err)
		}
		var e historyEntry
		if json.Unmarshal(f.raw, &e) != nil || (len(task.retryPayload) > 0 && bytes.Contains(f.raw, task.retryPayload)) {
			t.Fatal("invalid summary or leaked scope")
		}
		return e
	}
	if !record().Retryable || !bytes.Equal(f.payload, task.retryPayload) {
		t.Fatal("missing checkpoint")
	}
	load := func(retry, want bool) {
		t.Helper()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", nil)
		c.Params = gin.Params{{Key: "id", Value: task.ID}}
		e, payload, _, ok := s.loadHistoryItem(c, retry)
		if ok != want || ok && (e.Status != "unknown" || !bytes.Equal(payload, task.retryPayload)) {
			t.Fatal(e, ok)
		}
	}
	s.publishLocked(task)
	if s.task.retryPayload != nil {
		t.Fatal("polling retained retry data")
	}
	load(true, false)
	s.task = nil
	load(false, false)
	load(true, true)
	if !bytes.Contains(f.raw, []byte(`"status":"running"`)) {
		t.Fatal("modified original checkpoint")
	}
	task.Status = "failed"
	if !record().Retryable || len(f.payload) == 0 {
		t.Fatal("lost failure scope")
	}
	task.Status = "succeeded"
	if record().Retryable || len(f.payload) > 0 {
		t.Fatal("retained successful scope")
	}
	task = Task{ID: newID(), placement: profilePlacementID(p), Kind: "restore", Status: "running", BackupID: newID()}
	if record().Retryable {
		t.Fatal("unpinned restore")
	}
	task.expectedCiphertextSHA256 = strings.Repeat("a", 64)
	if e := record(); !e.Retryable || e.Digest != task.expectedCiphertextSHA256 || len(f.payload) > 0 {
		t.Fatal(e)
	}
	load(true, false)
}
