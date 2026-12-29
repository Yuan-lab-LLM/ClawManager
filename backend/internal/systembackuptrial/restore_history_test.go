package systembackuptrial

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"clawreef/internal/utils"
	"github.com/gin-gonic/gin"
)

type restoreHistoryFixture struct {
	scheduleFixture
	query  string
	args   []driver.NamedValue
	record historyEntry
}

func (f *restoreHistoryFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *restoreHistoryFixture) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	f.query = q
	f.args = append([]driver.NamedValue(nil), args...)
	raw, err := json.Marshal(f.record)
	return &scheduleRow{[]string{"summary"}, []driver.Value{raw}}, err
}

func TestRestoreHistorySearch(t *testing.T) {
	const secret = "restore-list"
	t.Setenv("JWT_SECRET", secret)
	s, p, _ := trialEnvironmentFixture(t)
	id := strings.Repeat("b", 32)
	f := &restoreHistoryFixture{record: historyEntry{Kind: "restore", ID: id, Status: "running"}}
	s.db = sql.OpenDB(f)
	defer s.db.Close()
	router := gin.New()
	s.Register(router.Group("/api/v1"), trialTestUsers{})
	request := func(user int, method, path string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/admin/system-backup/trial/history"+path, nil)
		if user > 0 {
			token, err := utils.GenerateToken(utils.TokenClaims{UserID: user, TokenType: "access"}, secret, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s: %d want %d", path, rec.Code, want)
		}
		return rec.Body.String()
	}
	request(0, "GET", "?result=failed", 401)
	request(2, "GET", "?q=abcd", 403)
	for _, suffix := range []string{"?result=other", "?result=failed&filter=issues", "?q=abc%25", "?q=" + id + "b", "/" + id + "?result=failed"} {
		request(1, "GET", suffix, 400)
	}
	request(1, "POST", "/"+id+"/verify?q=a", 400)
	active := strings.Repeat("c", 32)
	s.task = &Task{ID: active, Status: "running"}
	got := request(1, "GET", "?result=unknown&q=ABcd&page=2", 200)
	if !strings.Contains(got, `"status":"unknown"`) || !strings.Contains(f.query, "task_id<>?") || !strings.Contains(f.query, "LOCATE(?,task_id)") || !strings.Contains(f.query, "LOCATE(?,summary->>'$.backup_id')") || len(f.args) != 6 ||
		f.args[0].Value != profilePlacementID(p) || f.args[1].Value != active || f.args[2].Value != "abcd" || f.args[3].Value != "abcd" || f.args[4].Value != int64(11) || f.args[5].Value != int64(10) {
		t.Fatal(got, f.query, f.args)
	}
	s.task.ID = id
	f.record.Retryable = true
	if activeRow := request(1, "GET", "?q=b", 200); !strings.Contains(activeRow, `"status":"running"`) || strings.Contains(activeRow, "retryable") {
		t.Fatal("active restore misclassified")
	}
	for _, status := range []string{"failed", "succeeded"} {
		request(1, "GET", "?result="+status, 200)
		if !strings.Contains(f.query, "summary->>'$.kind'='restore' AND summary->>'$.status'=?") || f.args[1].Value != status {
			t.Fatal(f.query, f.args)
		}
	}
	request(1, "GET", "?result=reset", 200)
	if !strings.Contains(f.query, "summary->>'$.kind'='reset_restore'") {
		t.Fatal(f.query)
	}
	p.Side = "source"
	s.instanceProfile = &p
	request(1, "GET", "?result=failed", 400)
	request(1, "GET", "?q=abc", 400)
	s.task.ID = active
	f.record.Kind = "backup"
	got = request(1, "GET", "?filter=unknown", 200)
	if !strings.Contains(got, `"status":"unknown"`) || !strings.Contains(got, `"retryable":true`) ||
		!strings.Contains(f.query, backupRecord+" AND "+unresolvedRecord) || f.args[0].Value != profilePlacementID(p) || f.args[1].Value != active {
		t.Fatal(got, f.query, f.args)
	}
	request(1, "GET", "/"+id+"?filter=unknown", 400)
	request(1, "POST", "/"+id+"/verify?filter=unknown", 400)
}
