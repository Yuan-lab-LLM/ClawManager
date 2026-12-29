package systembackuptrial

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"clawreef/internal/utils"
	"github.com/gin-gonic/gin"
)

func TestScheduleCalendar(t *testing.T) {
	for _, tc := range []struct {
		now, clock string
		day        int
		want       string
	}{
		{"2026-12-31T15:59:59Z", "00:00", -1, "2027-01-01 00:00"},
		{"2026-12-31T16:00:00Z", "00:00", -1, "2027-01-02 00:00"},
		{"2026-12-31T16:00:00Z", "00:00", 5, "2027-01-08 00:00"},
		{"2026-12-31T16:00:00Z", "00:01", 5, "2027-01-01 00:01"},
		{"2026-12-31T16:00:00Z", "00:01", 0, "2027-01-03 00:01"},
	} {
		now, _ := time.Parse(time.RFC3339, tc.now)
		ms, err := nextOccurrence(now, tc.clock, tc.day)
		if err != nil || time.UnixMilli(ms).In(scheduleZone).Format("2006-01-02 15:04") != tc.want {
			t.Fatalf("%+v: %d %v", tc, ms, err)
		}
	}
	for _, clock := range []string{"", "2:00", "24:00", "12:60", "12:01:00"} {
		if _, err := nextOccurrence(time.Now(), clock, -1); err == nil {
			t.Fatal(clock)
		}
	}
	for _, day := range []int{-2, 7} {
		if _, err := nextOccurrence(time.Now(), "04:00", day); err == nil {
			t.Fatal(day)
		}
	}
}

type scheduleFixture struct {
	summary []byte
	driver.Connector
	driver.Conn
	b      backupSchedule
	admin  bool
	lost   bool
	claims int
}

func (f *scheduleFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *scheduleFixture) Close() error                                 { return nil }

type scheduleRow struct {
	columns []string
	values  []driver.Value
}

func (r *scheduleRow) Columns() []string { return r.columns }
func (r *scheduleRow) Close() error      { return nil }
func (r *scheduleRow) Next(out []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(out, r.values)
	r.values = nil
	return nil
}
func (f *scheduleFixture) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	b := f.b
	if strings.Contains(q, "FROM users") {
		return &scheduleRow{[]string{"active"}, []driver.Value{f.admin}}, nil
	}
	if !strings.Contains(q, "FROM trial_backup_schedules") {
		return nil, errors.New("unexpected read")
	}
	return &scheduleRow{make([]string, 11), []driver.Value{b.Revision, b.Enabled, b.Time, int64(b.Weekday), b.Next, b.Last, b.LastTask, b.LastStatus, int64(b.actor), b.profile, f.summary}}, nil
}
func (f *scheduleFixture) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if q == auditInsert {
		return driver.RowsAffected(1), nil
	}
	if strings.Contains(q, "SET revision=") {
		if args[8].Value != f.b.Revision {
			return driver.RowsAffected(0), nil
		}
		f.b.Revision = args[0].Value.(string)
		f.b.Enabled = args[3].Value.(bool)
		f.b.Next = args[6].Value.(int64)
	} else if strings.Contains(q, "SET next_ms=") && strings.Contains(q, "revision=? AND enabled=1 AND next_ms=?") {
		if f.lost || args[7].Value != f.b.Next || args[6].Value != f.b.Revision {
			return driver.RowsAffected(0), nil
		}
		f.claims++
		f.b.Next = args[0].Value.(int64)
		f.b.LastStatus = args[3].Value.(string)
		f.b.Enabled = args[4].Value.(bool)
	} else if strings.Contains(q, "SET last_task_id=''") {
		f.b.LastStatus = args[0].Value.(string)
	} else {
		return nil, errors.New("unexpected write")
	}
	return driver.RowsAffected(1), nil
}
func scheduleService(t *testing.T) (*Service, *scheduleFixture) {
	s, p, _ := trialEnvironmentFixture(t)
	p.Side = "source"
	p.Source.LiteSiteSnapshotUID = "33333333-2222-4333-8444-555555555555"
	s.instanceProfile = &p
	f := &scheduleFixture{admin: true, b: backupSchedule{Revision: strings.Repeat("a", 32), Time: "01:00", Weekday: -1, Enabled: true, actor: 1, profile: retryFingerprint(p)}}
	s.db = sql.OpenDB(f)
	t.Cleanup(func() { s.db.Close() })
	return s, f
}
func TestScheduleClaimAndSkip(t *testing.T) {
	now := time.Now()
	for _, reason := range []string{"missed", "admin_unavailable", "trial_task_running", "lost", "changed", "disabled", "future", "target"} {
		t.Run(reason, func(t *testing.T) {
			s, f := scheduleService(t)
			s.task = &Task{ID: "manual", Status: "running"}
			f.b.Next = now.UnixMilli()
			want := 1
			switch reason {
			case "missed":
				f.b.Next -= 15 * 60 * 1000
			case "admin_unavailable":
				f.admin = false
			case "lost":
				f.lost = true
				want = 0
			case "changed":
				f.b.profile = "old"
				want = 0
			case "disabled":
				f.b.Enabled = false
				want = 0
			case "future":
				f.b.Next++
				want = 0
			case "target":
				s.instanceProfile.Side = "target"
				want = 0
			}
			for range 2 {
				if err := s.runDueSchedule(context.Background(), now); err != nil {
					t.Fatal(err)
				}
			}
			if f.claims != want || want == 1 && f.b.LastStatus != reason || reason == "admin_unavailable" && f.b.Enabled || s.task.ID != "manual" {
				t.Fatalf("claims=%d status=%s", f.claims, f.b.LastStatus)
			}
		})
	}
}
func TestScheduleAPIAdmission(t *testing.T) {
	const secret = "test-only-schedule"
	t.Setenv("JWT_SECRET", secret)
	s, _ := scheduleService(t)
	r := gin.New()
	s.Register(r.Group("/api/v1"), trialTestUsers{})
	for _, tc := range []struct {
		user         int
		method, body string
		want         int
	}{
		{0, "GET", "", 401}, {2, "PUT", "{}", 403}, {3, "GET", "", 403}, {1, "GET", "", 200},
		{1, "PUT", `{"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","time":"01:00","enabled":false,"weekday":-1}`, 200},
		{1, "PUT", `{"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","time":"01:00","enabled":true,"weekday":-1}`, 409},
		{1, "PUT", `{"time":"12:00","weekday":-1}`, 400},
		{1, "PUT", `{"time":"12:00","enabled":true,"weekday":7}`, 400},
		{1, "PUT", `{"time":"12:00","enabled":true,"weekday":-1,"actor_id":5}`, 400},
	} {
		req := httptest.NewRequest(tc.method, "/api/v1/admin/system-backup/trial/schedule", strings.NewReader(tc.body))
		if tc.user != 0 {
			tok, err := utils.GenerateToken(utils.TokenClaims{UserID: tc.user, TokenType: "access"}, secret, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%+v: %d", tc, rec.Code)
		}
	}
}
