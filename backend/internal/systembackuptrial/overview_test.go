package systembackuptrial

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"clawreef/internal/utils"
	"github.com/gin-gonic/gin"
)

type overviewFixture struct {
	scheduleFixture
	placement   string
	unavailable bool
	filter      string
	latest      []driver.Value
	target      bool
	active      string
}

func (f *overviewFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *overviewFixture) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if f.unavailable {
		return nil, errors.New("offline")
	}
	if strings.Contains(q, "FROM trial_backup_schedules") {
		return f.scheduleFixture.QueryContext(context.Background(), q, args)
	}
	if strings.Contains(q, "FROM trial_backup_retention") {
		return &scheduleRow{make([]string, 12), nil}, nil
	}
	if strings.HasPrefix(q, "SELECT task_id,summary->>") {
		if len(args) != 2 || args[0].Value != f.placement || args[1].Value != f.active || !strings.Contains(q, "task_id<>?") ||
			!strings.Contains(q, "ORDER BY started_ms DESC,task_id DESC LIMIT 1") ||
			f.target != strings.Contains(q, "IN ('restore','reset_restore')") || f.target == strings.Contains(q, backupRecord) {
			return nil, errors.New("wrong alert scope")
		}
		return &scheduleRow{make([]string, 3), f.latest}, nil
	}
	if q == overviewQuery {
		if len(args) != 5 || args[4].Value != f.placement || args[1].Value.(int64)-args[0].Value.(int64) != 7*86400000 || args[0].Value != args[2].Value || args[1].Value != args[3].Value || strings.Contains(q, "LIMIT") {
			return nil, errors.New("wrong overview window or placement")
		}
		return &scheduleRow{make([]string, 11), []driver.Value{int64(17), int64(12), int64(4), int64(8), int64(3200), int64(4200), int64(10), int64(1), int64(2), int64(1), int64(1)}}, nil
	}
	pred, values, ok := overviewFilter(f.filter, time.Now())
	if !ok || !strings.Contains(q, backupRecord+" AND "+pred) || len(args) != len(values)+3 || args[0].Value != f.placement || args[len(args)-1].Value != int64(10) {
		return nil, errors.New("wrong history filter")
	}
	return &scheduleRow{[]string{"summary"}, nil}, nil
}

func TestOverviewAdmissionAndFilters(t *testing.T) {
	const secret = "test-overview"
	t.Setenv("JWT_SECRET", secret)
	s, _ := scheduleService(t)
	s.db.Close()
	f := &overviewFixture{placement: s.placementID()}
	s.db = sql.OpenDB(f)
	r := gin.New()
	s.Register(r.Group("/api/v1"), trialTestUsers{})
	request := func(user int, path string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/admin/system-backup/trial/"+path, nil)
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
			t.Fatalf("%s: %d want %d", path, rec.Code, want)
		}
		if rec.Code == 200 && rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cacheable overview")
		}
		return rec.Body.Bytes()
	}
	request(0, "alerts", 401)
	request(2, "alerts", 403)
	request(3, "alerts", 403)
	var alerts backupAlerts
	if err := json.Unmarshal(request(1, "alerts", 200), &alerts); err != nil || !alerts.Failed || alerts.Freshness != "" || alerts.Skipped {
		t.Fatal(alerts, err)
	}
	if alerts.Archives != 4 {
		t.Fatal(alerts)
	}
	f.latest = []driver.Value{newID(), "backup", "running"}
	var pending backupAlerts
	if err := json.Unmarshal(request(1, "alerts", 200), &pending); err != nil || !pending.Pending || pending.Failed {
		t.Fatal(pending, err)
	}
	var overview backupOverview
	if err := json.Unmarshal(request(1, "overview", 200), &overview); err != nil || !overview.Pending {
		t.Fatal(overview, err)
	}
	f.latest = nil
	request(0, "overview", 401)
	request(2, "overview", 403)
	request(3, "overview", 403)
	var got backupOverview
	if err := json.Unmarshal(request(1, "overview", 200), &got); err != nil || got.Retained != 17 || got.Locked != 4 || got.Changed != 2 || got.Scheduled != 12 || got.RecentFailure != 1 || got.LastSuccess != 3200 || got.LastFailure != 4200 {
		t.Fatal(got, err)
	}
	for _, filter := range []string{"failed", "failures", "issues", "locked"} {
		f.filter = filter
		request(1, "history?page=2&filter="+filter, 200)
	}
	request(1, "history?filter=unsupported", 400)
	request(1, "history/"+strings.Repeat("a", 32)+"?filter=locked", 400)
	f.unavailable = true
	request(1, "overview", 503)
	request(1, "alerts", 503)
	f.unavailable = false
	s.instanceProfile.Side = "target"
	f.placement, f.target = s.placementID(), true
	request(1, "overview", 404)
	request(1, "alerts", 204)
	request(1, "history?filter=issues", 400)
	request(2, "alerts", 403)
	for _, tc := range []struct{ kind, status, issue string }{
		{"restore", "failed", "failed"}, {"restore", "running", "unknown"}, {"restore", "unknown", "unknown"},
		{"reset_restore", "running", "reset_unknown"}, {"reset_restore", "failed", "reset_failed"},
		{"restore", "succeeded", ""}, {"reset_restore", "succeeded", ""},
	} {
		id := newID()
		f.latest = []driver.Value{id, tc.kind, tc.status}
		if tc.issue == "" {
			request(1, "alerts", 204)
			continue
		}
		raw := request(1, "alerts", 200)
		var a backupAlerts
		if err := json.Unmarshal(raw, &a); err != nil || a.Restore != tc.issue || a.Freshness != "" || a.Storage != "" || a.Failed || strings.Contains(string(raw), id) {
			t.Fatal(tc, string(raw), err)
		}
	}
	// Simulate the live task starting between the snapshot of its ID and the row scan.
	f.active = newID()
	s.task = &Task{ID: f.active, Status: "running"}
	f.latest = []driver.Value{f.active, "restore", "running"}
	request(1, "alerts", 204)
	f.unavailable = true
	request(1, "alerts", 503)
}
