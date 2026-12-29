package systembackuptrial

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"clawreef/internal/utils"
	"github.com/gin-gonic/gin"
)

type auditFixture struct {
	scheduleFixture
	placement string
	events    []auditEvent
}

func (f *auditFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *auditFixture) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if q != auditInsert {
		return f.scheduleFixture.ExecContext(ctx, q, args)
	}
	if len(args) != 8 || args[0].Value != f.placement || ctx.Err() != nil {
		return nil, errors.New("wrong placement or canceled")
	}
	e := auditEvent{At: args[1].Value.(int64), Actor: int(args[2].Value.(int64)), Action: args[3].Value.(string), Result: args[4].Value.(string), Object: args[5].Value.(string), Automatic: args[6].Value.(bool)}
	if err := json.Unmarshal(args[7].Value.([]byte), &e.Details); err != nil {
		return nil, err
	}
	f.events = append(f.events, e)
	return driver.RowsAffected(1), nil
}

type auditRows struct{ index int }

func (*auditRows) Columns() []string { return make([]string, 8) }
func (*auditRows) Close() error      { return nil }
func (r *auditRows) Next(v []driver.Value) error {
	if r.index == 11 {
		return io.EOF
	}
	copy(v, []driver.Value{int64(9007199254740995) - int64(r.index), int64(1000), int64(17), "download", "succeeded", strings.Repeat("a", 32), false, []byte(`{"hidden":"not-for-client"}`)})
	r.index++
	return nil
}

func (f *auditFixture) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(q, "FROM trial_backup_audit") {
		return f.scheduleFixture.QueryContext(ctx, q, args)
	}
	if !strings.Contains(q, "WHERE placement_id=? AND action_name='download' AND seq<? ORDER BY seq DESC LIMIT 11") || len(args) != 2 || args[0].Value != f.placement || args[1].Value != int64(9007199254740996) {
		return nil, errors.New("wrong filter or pagination")
	}
	return &auditRows{}, nil
}

func TestAuditRoutesAndDownloadIdentity(t *testing.T) {
	const secret = "trial-audit-test"
	t.Setenv("JWT_SECRET", secret)
	s, original := scheduleService(t)
	s.db.Close()
	f := &auditFixture{scheduleFixture: *original, placement: s.placementID()}
	s.db = sql.OpenDB(f)
	r := gin.New()
	s.Register(r.Group("/api/v1"), trialTestUsers{})
	request := func(actor int, method, path, body string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/admin/system-backup/trial/"+path, strings.NewReader(body))
		if actor > 0 {
			token, err := utils.GenerateToken(utils.TokenClaims{UserID: actor, TokenType: "access"}, secret, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %d want %d", path, w.Code, want)
		}
		return w
	}
	request(0, "GET", "audit", "", nil, 401)
	request(2, "GET", "audit", "", nil, 403)
	request(3, "GET", "audit", "", nil, 403)
	for _, bad := range []string{"?before=-1", "?filter=bad", "?before=oops", "?before=0"} {
		request(1, "GET", "audit"+bad, "", nil, 400)
	}
	w := request(1, "GET", "audit?filter=download&before=9007199254740996", "", nil, 200)
	var page struct {
		Items []auditEvent
		More  bool
	}
	if json.Unmarshal(w.Body.Bytes(), &page) != nil || !page.More || len(page.Items) != 10 || page.Items[0].Seq != 9007199254740995 || strings.Contains(w.Body.String(), "not-for-client") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Body.String())
	}
	id := strings.Repeat("a", 32)
	path := "backups/" + id + "/"
	digest := strings.Repeat("c", 64)
	ticket := request(17, "POST", path+"transfer-ticket", `{"ciphertext_sha256":"`+digest+`"}`, nil, 204).Result().Cookies()[0]
	if len(f.events) != 0 {
		t.Fatal("ticket creation counted as a download")
	}
	// The fixture has no readable delivery. The request uses the issuing
	// administrator's identity, not an ambient login or an ID from the body.
	w = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/admin/system-backup/trial/"+path+"delivery", nil)
	req.AddCookie(ticket)
	r.ServeHTTP(w, req)
	if w.Code < 400 || len(f.events) != 1 || f.events[0].Action != "download" || f.events[0].Actor != 17 || f.events[0].Result == "succeeded" || f.events[0].Object != id {
		t.Fatal(w.Code, f.events)
	}
	request(0, "GET", path+"delivery", "", ticket, 403)
	request(1, "GET", "backups/bad-secret/transfer?token=secret", "", nil, 400)
	// Pausing remains available with an unregistered live workspace.
	request(1, "PUT", "schedule", fmt.Sprintf(`{"revision":"%s","enabled":false,"time":"09:25","weekday":-1}`, f.b.Revision), nil, 200)
	request(1, "POST", "backups/"+id+"/restore?expected_ciphertext_sha256=invalid", "", nil, 400)
	raw, _ := json.Marshal(f.events)
	if len(f.events) != 4 || strings.Contains(string(raw), "secret") || strings.Contains(string(raw), ticket.Value) || strings.Contains(string(raw), digest) || f.events[1].Result != "rejected" || f.events[2].Details.Time != "09:25" || f.events[2].Result != "succeeded" || f.events[3].Action != "restore" || f.events[3].Result != "rejected" {
		t.Fatal(string(raw))
	}
	s.auditTask(Task{Actor: 17, Kind: "restore", Status: "succeeded", BackupID: id, placement: f.placement})
	s.auditTask(Task{Actor: 1, Kind: "backup", Status: "failed", ID: id, Scheduled: 1, placement: f.placement})
	if len(f.events) != 6 || !f.events[5].Automatic || f.events[4].Object != id || f.events[4].Result != "succeeded" {
		t.Fatal(f.events)
	}
	w = request(1, "PUT", "schedule", fmt.Sprintf(`{"revision":"%s","enabled":true,"time":"09:25","weekday":-1}`, f.b.Revision), nil, 409)
	if !strings.Contains(w.Body.String(), "schedule_workspace_unavailable") || len(f.events) != 7 || f.events[6].Result != "rejected" || f.b.Enabled {
		t.Fatal(w.Body.String(), f.events)
	}
}
