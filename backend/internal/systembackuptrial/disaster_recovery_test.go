package systembackuptrial

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRemotePolicySafety(t *testing.T) {
	p := trialEnvironment{Side: "source", Source: trialPlacement{OffsiteSecret: "writer"}}
	policy := remotePolicy{Keep: 1, Days: 30}
	now := time.Now().UTC()
	entry := func(i int) historyEntry {
		return historyEntry{ID: fmt.Sprintf("%032x", i), Kind: "backup", Status: "succeeded", Verified: true, Started: now.AddDate(0, 0, -40).UnixMilli(), Scheduled: 1, Archive: "deleted", DeletedAt: now.Add(-time.Hour).UnixMilli(), Offsite: &offsiteCopy{Destination: strings.Repeat("a", 64), Binding: offsiteBinding(p), Status: "verified", SHA256: strings.Repeat("b", 64), Version: "v", Size: 80}}
	}
	var plan remotePlan
	add := func(e historyEntry) { plan.consider(p, strings.Repeat("a", 64), policy, now, e) }
	e := entry(1)
	e.Coverage = "partial"
	add(e)
	if len(plan.Protected) != 0 {
		t.Fatal("partial copy counted as full")
	}
	add(entry(2))
	e = entry(3)
	e.LockedBy = 42
	add(e)
	e = entry(4)
	e.Scheduled = 0
	add(e)
	e = entry(5)
	e.Archive = "present"
	add(e)
	e = entry(6)
	e.Started = now.Add(-time.Hour).UnixMilli()
	add(e)
	e = entry(7)
	e.Offsite.Version = "null"
	add(e)
	e = entry(8)
	e.Offsite.Destination = strings.Repeat("f", 64)
	add(e)
	e = entry(9)
	e.Offsite.Status = "failed"
	add(e)
	if len(plan.Candidates) != 0 || len(plan.Protected) != 1 {
		t.Fatal("unsafe expiry")
	}
	for i := 10; i < 30; i++ {
		add(entry(i))
	}
	if len(plan.Candidates) != 10 || plan.Bytes != 800 || plan.Candidates[0].ID != entry(10).ID {
		t.Fatal("batch")
	}
}

type expiryDB struct {
	scheduleFixture
	states  []string
	blocked bool
}

func (f *expiryDB) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *expiryDB) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if !strings.Contains(q, "locked_by") || !strings.Contains(q, "offsite.version") || args[4].Value != "exact-v" {
		return nil, errConfig
	}
	if f.blocked {
		return driver.RowsAffected(0), nil
	}
	f.states = append(f.states, args[0].Value.(string))
	return driver.RowsAffected(1), nil
}
func TestOffsiteExpiryPinnedDelete(t *testing.T) {
	var requests atomic.Int32
	p := trialEnvironment{Side: "source"}
	id := strings.Repeat("a", 32)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "DELETE" || r.URL.Path != "/trial-expiry/"+offsiteKey(p, id) || r.URL.Query().Get("versionId") != "exact-v" {
			t.Error("unscoped deletion")
		}
		requests.Add(1)
		w.WriteHeader(204)
	}))
	defer server.Close()
	cleaner, err := (offsiteConfig{Endpoint: strings.TrimPrefix(server.URL, "https://"), Region: "us-east-1", Bucket: "trial-expiry", AccessKey: "test-cleaner", SecretKey: "example-token"}).store(server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	db := &expiryDB{blocked: true}
	s := New(os.Getenv)
	s.db = sql.OpenDB(db)
	defer s.db.Close()
	e := historyEntry{ID: id, Offsite: &offsiteCopy{Status: "verified", Size: 128, Binding: offsiteBinding(p), Destination: cleaner.destination, Version: "exact-v"}}
	if s.expireVersion(t.Context(), p, cleaner, e) == nil || requests.Load() != 0 {
		t.Fatal("claim conflict")
	}
	db.blocked = false
	if err := s.expireVersion(t.Context(), p, cleaner, e); err != nil || requests.Load() != 1 || strings.Join(db.states, ",") != "expiring,expired" {
		t.Fatal("expiry", err, db.states)
	}
}

func TestAdministratorDelivery(t *testing.T) {
	var calls atomic.Int32
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n alertNotice
		if json.NewDecoder(r.Body).Decode(&n) != nil || r.Header.Get("Authorization") != "Bearer test-only" || n.Site != "dr" || r.Method != "POST" {
			t.Error("bad delivery")
		}
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(503)
			return
		case 2:
			if n.Event != "alert" || strings.Join(n.Issues, ",") != "backup_failed,offsite_issue" {
				t.Error(n)
			}
		case 3:
			if n.Event != "recovered" {
				t.Error(n)
			}
		case 4:
			http.Redirect(w, r, "/other", 307)
			return
		default:
			t.Error("duplicate or redirect")
		}
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	file := filepath.Join(t.TempDir(), "notice.json")
	raw, _ := json.Marshal(map[string]string{"url": receiver.URL, "token": "test-only"})
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	p := trialEnvironment{Side: "source", Source: trialPlacement{Namespace: "dr"}}
	var d notificationDelivery
	send := func(a *backupAlerts) error {
		return d.notify(t.Context(), file, p, a, nil, receiver.Client().Transport)
	}
	ok, bad := &backupAlerts{}, &backupAlerts{Failed: true, OffsiteIssues: 1}
	if send(ok) != nil || calls.Load() != 0 || send(bad) == nil || send(bad) != nil || send(bad) != nil || calls.Load() != 2 || send(ok) != nil || send(ok) != nil || calls.Load() != 3 || send(bad) == nil || calls.Load() != 4 {
		t.Fatal("delivery sequence", calls.Load())
	}
}
