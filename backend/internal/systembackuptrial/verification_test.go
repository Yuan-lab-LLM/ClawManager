package systembackuptrial

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	staging "clawreef/internal/systembackuptrial/envelope"
	"clawreef/internal/utils"
	"github.com/gin-gonic/gin"
)

type checkFixture struct {
	scheduleFixture
	until     int64
	entries   []historyEntry
	completed chan string
}

func (f *checkFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *checkFixture) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	b := f.b
	switch {
	case strings.Contains(q, "FROM trial_archive_checks"):
		return &scheduleRow{make([]string, 13), []driver.Value{b.Revision, b.profile, int64(b.actor), b.Enabled, b.Time, int64(b.Weekday), b.Next, b.Last, f.until, b.LastStatus, int64(0), int64(0), int64(0)}}, nil
	case strings.Contains(q, "LIMIT 6"):
		return &scheduleRow{make([]string, 3), nil}, nil
	case strings.Contains(q, "FROM trial_backup_history"):
		var batch []historyEntry
		for _, e := range f.entries {
			if e.Started < args[1].Value.(int64) {
				batch = append(batch, e)
				break
			}
		}
		return &retentionRows{batch}, nil
	}
	return f.scheduleFixture.QueryContext(ctx, q, args)
}

func (f *checkFixture) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	switch {
	case strings.Contains(q, "SET last_ms="):
		if f.lost || args[8].Value != f.b.Revision || args[9].Value != f.b.Next || args[10].Value != f.b.Last {
			return driver.RowsAffected(0), nil
		}
		f.claims++
		f.b.Last = args[0].Value.(int64)
		f.b.LastStatus = args[4].Value.(string)
		f.b.Next = args[5].Value.(int64)
		f.b.Enabled = args[6].Value.(bool)
	case strings.Contains(q, "SET summary=JSON_SET"):
		for i, e := range f.entries {
			if e.ID == args[4].Value {
				f.entries[i].Archive = args[0].Value.(string)
				f.entries[i].Checked = args[1].Value.(int64)
				return driver.RowsAffected(1), nil
			}
		}
		return driver.RowsAffected(0), nil
	case strings.Contains(q, "SET verified_count="):
	case strings.Contains(q, "SET last_status="):
		if args[0].Value == "issues" && (args[1].Value != int64(1) || args[2].Value != int64(1) || args[3].Value != int64(1)) {
			return nil, errors.New("wrong totals")
		}
		f.completed <- args[0].Value.(string)
	default:
		return f.scheduleFixture.ExecContext(ctx, q, args)
	}
	return driver.RowsAffected(1), nil
}

func checkService(t *testing.T) (*Service, *checkFixture) {
	s, b := scheduleService(t)
	s.db.Close()
	f := &checkFixture{scheduleFixture: *b, completed: make(chan string, 1)}
	s.db = sql.OpenDB(f)
	return s, f
}

func TestVerificationClaims(t *testing.T) {
	for _, tc := range []string{"missed", "busy", "target", "lost", "no-admin", "disabled", "stale", "expired", "pending", "future", "empty"} {
		t.Run(tc, func(t *testing.T) {
			s, f := checkService(t)
			now := time.Now()
			f.b.Next = now.UnixMilli()
			want := ""
			switch tc {
			case "missed":
				f.b.Next -= 15 * 60000
				want = "missed"
			case "busy":
				s.checking = true
			case "target":
				s.instanceProfile.Side = "target"
			case "lost":
				f.lost = true
			case "no-admin":
				f.admin = false
				want = "admin_unavailable"
			case "disabled":
				f.b.Enabled = false
			case "stale":
				f.b.profile = "other"
			case "pending":
				f.b.LastStatus = "running"
				f.until = now.Add(time.Minute).UnixMilli()
			case "expired":
				f.b.LastStatus = "running"
				f.until = now.Add(-time.Minute).UnixMilli()
				want = "running"
			case "future":
				f.b.Next++
			case "empty":
				want = "running"
			}
			if err := s.dueVerification(t.Context(), t.Context(), now); err != nil {
				t.Fatal(err)
			}
			if want == "running" {
				select {
				case result := <-f.completed:
					if result != "empty" {
						t.Fatal(result)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("worker timeout")
				}
			}
			if err := s.dueVerification(t.Context(), t.Context(), now); err != nil {
				t.Fatal(err)
			}
			if want == "" && f.claims != 0 || want != "" && (f.claims != 1 || f.b.LastStatus != want) || !f.admin && f.b.Enabled {
				t.Fatal(f.claims, f.b)
			}
		})
	}
}

func TestVerificationReadback(t *testing.T) {
	s, f := checkService(t)
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	s.env = func(k string) string {
		if k == "SYSTEM_BACKUP_TRIAL_READ_DIR" {
			return dir
		}
		return ""
	}
	for i := 3; i >= 1; i-- {
		e := retentionEntry(i)
		e.Mode = "selected"
		e.Scheduled = 0
		e.LiteDigest = ""
		if i > 1 {
			r, err := staging.SealFile(t.Context(), root, binding(e.ID).Path, taskKey(make([]byte, 32), e.ID), binding(e.ID), func(w io.Writer) error { _, err := io.WriteString(w, "payload"); return err })
			if err != nil {
				t.Fatal(err)
			}
			e.Digest = r.SHA256
			raw, _ := json.Marshal(artifact{Receipt: r})
			if err := root.WriteFile(e.ID+".receipt", raw, 0600); err != nil {
				t.Fatal(err)
			}
			if i == 2 {
				if err := root.Chmod(r.Name, 0600); err != nil {
					t.Fatal(err)
				}
				if err := root.WriteFile(r.Name, make([]byte, r.Size), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if i == 3 {
			e.LockedBy = 1
		}
		f.entries = append(f.entries, e)
	}
	s.runVerification(t.Context(), *s.instanceProfile, "test", time.Now().UnixMilli())
	select {
	case status := <-f.completed:
		if status != "issues" {
			t.Fatal(status)
		}
	default:
		t.Fatal("no result")
	}
	for i, want := range []string{"verified", "changed", "unavailable"} {
		e := f.entries[i]
		if e.Archive != want || e.Checked == 0 || eligibleForRetention(e, allBackups) != (i == 0) {
			t.Fatal(i, e.Archive)
		}
	}
	if f.entries[0].LockedBy != 1 {
		t.Fatal("lock changed")
	}
}

func TestVerificationAPI(t *testing.T) {
	const secret = "test-verification"
	t.Setenv("JWT_SECRET", secret)
	s, f := checkService(t)
	r := gin.New()
	s.Register(r.Group("/api/v1"), trialTestUsers{})
	f.b.Next = time.Now().Add(time.Hour).UnixMilli()
	next := f.b.Next
	for _, tc := range []struct {
		user         int
		method, body string
		want         int
	}{
		{0, "GET", "", 401}, {2, "POST", `{"last_ms":0}`, 403}, {1, "GET", "", 200},
		{1, "PUT", `{"time":"25:00","weekday":-1,"enabled":true}`, 400},
		{1, "PUT", `{"time":"03:00","weekday":-1,"enabled":true,"revision":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`, 409},
		{1, "POST", `{"last_ms":0,"path":"invalid"}`, 400},
		{1, "POST", `{"last_ms":0,"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, 202},
		{1, "POST", `{"last_ms":0,"revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, 409},
	} {
		path := "/api/v1/admin/system-backup/trial/verification"
		if tc.method == "POST" {
			path += "/run"
		}
		req := httptest.NewRequest(tc.method, path, strings.NewReader(tc.body))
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
		if tc.want == 202 {
			select {
			case <-f.completed:
			case <-time.After(3 * time.Second):
				t.Fatal("timeout")
			}
			if f.b.Next != next {
				t.Fatal("manual run moved schedule")
			}
		}
	}
}
