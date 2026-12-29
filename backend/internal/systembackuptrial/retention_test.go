package systembackuptrial

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"clawreef/internal/utils"
	"github.com/gin-gonic/gin"

	staging "clawreef/internal/systembackuptrial/envelope"
)

func TestRetentionVolumeSizes(t *testing.T) {
	c, err := volumeSizes(1000, 200, 4096)
	if err != nil || c.Available != 819200 || c.Total != 4096000 || c.UsedPercent != 80 {
		t.Fatal(c, err)
	}
	for _, v := range [][3]uint64{{0, 0, 1}, {100, 101, 4096}, {1, 1, 0}, {1 << 63, 1, 2}} {
		if _, err := volumeSizes(v[0], v[1], v[2]); err == nil {
			t.Fatal(v)
		}
	}
}
func TestScheduleSourceUpgradeBinding(t *testing.T) {
	s, p, _ := trialEnvironmentFixture(t)
	p.Side = "source"
	old := retryFingerprint(p)
	prior := p.Source.Image
	p.Source.Image = strings.Replace(prior, strings.Repeat("a", 64), strings.Repeat("c", 64), 1)
	if s.scheduleMatches(p, old) {
		t.Fatal("implicit upgrade accepted")
	}
	s.env = func(string) string { return prior + "," + p.Source.Image }
	if !s.scheduleMatches(p, old) {
		t.Fatal("explicit image transition failed")
	}
	p.Source.LiteSiteSnapshotUID = "different"
	if s.scheduleMatches(p, old) {
		t.Fatal("snapshot drift accepted")
	}
}

func retentionEntry(n int) historyEntry {
	id := fmt.Sprintf("%032x", n)
	return historyEntry{ID: id, BackupID: id, Kind: "backup", Mode: "lite_site", Coverage: "full", Scheduled: int64(n), Started: int64(n), Finished: int64(n) + 1, Verified: true, Status: "succeeded", Digest: strings.Repeat("a", 64), LiteDigest: strings.Repeat("b", 64), Bytes: 4}
}
func TestRetentionCoverage(t *testing.T) {
	full := historySummary(Task{Kind: "backup", BackupMode: "lite_site", selection: &backupSelection{Mode: "all"}})
	partial := historySummary(Task{Kind: "backup", BackupMode: "lite_site", selection: &backupSelection{Mode: "selected"}})
	if full.Coverage != "full" || partial.Coverage != "partial" {
		t.Fatal(full, partial)
	}
	var plan retentionPlan
	for i := 6; i > 0; i-- {
		e := retentionEntry(i)
		e.Scheduled = 0
		switch i {
		case 6, 5:
			e.Coverage = "partial"
		case 4:
			e.Coverage = ""
		case 3:
			e.LockedBy = 7
		case 2:
			e.Scheduled = 2
			e.Coverage = ""
		}
		plan.add(e, 1, allBackups)
	}
	if plan.Unknown != 1 || plan.Locked != 1 || plan.Full != 1 || plan.Partial != 1 || len(plan.remove) != 2 || plan.remove[0].Started != 5 || plan.remove[1].Started != 1 || len(plan.retained) != 2 || plan.retained[1].Started != 2 {
		t.Fatal(plan)
	}
}

func TestRetentionWindow(t *testing.T) {
	var plan retentionPlan
	for _, change := range []func(*historyEntry){
		func(e *historyEntry) { e.Scheduled = 0 },
		func(e *historyEntry) { e.Kind = "restore" },
		func(e *historyEntry) { e.Status = "failed" },
		func(e *historyEntry) { e.Archive = "changed" },
		func(e *historyEntry) { e.Archive = "deleted" },
		func(e *historyEntry) { e.Archive = "deleting" },
		func(e *historyEntry) { e.LiteDigest = "" },
		func(e *historyEntry) { e.Verified = false },
		func(e *historyEntry) { e.BackupID = "other" },
	} {
		e := retentionEntry(30)
		change(&e)
		plan.add(e, 2, scheduledOnly)
	}
	for n := 20; n > 0; n-- {
		plan.add(retentionEntry(n), 2, scheduledOnly)
	}
	if plan.Count != 20 || len(plan.retained) != 2 || plan.retained[1].Scheduled != 19 || !plan.More || len(plan.remove) != 10 || plan.remove[0].Scheduled != 10 || plan.remove[9].Scheduled != 1 {
		t.Fatal("wrong retention window")
	}
}

type retentionRows struct{ entries []historyEntry }

func (r *retentionRows) Columns() []string { return []string{"task_id", "summary"} }
func (r *retentionRows) Close() error      { return nil }
func (r *retentionRows) Next(v []driver.Value) error {
	if len(r.entries) == 0 {
		return io.EOF
	}
	e := r.entries[0]
	r.entries = r.entries[1:]
	raw, _ := json.Marshal(e)
	v[0] = e.ID
	v[1] = raw
	return nil
}

type retentionFixture struct {
	scheduleFixture
	entries     []historyEntry
	auto        bool
	days        int
	scope       retentionScope
	fingerprint string
	pruned      []auditEvent
	deleted     string
}

func (f *retentionFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *retentionFixture) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "SELECT summary,retry_payload"):
		raw, _ := json.Marshal(f.entries[0])
		return &scheduleRow{[]string{"summary", "retry_payload"}, []driver.Value{raw, nil}}, nil
	case strings.Contains(q, "FROM trial_backup_history"):
		return &retentionRows{f.entries}, nil
	case strings.Contains(q, "FROM trial_backup_retention"):
		return &scheduleRow{make([]string, 12), []driver.Value{int64(f.days), string(f.scope), strings.Repeat("d", 32), f.fingerprint, int64(1), int64(1), int64(80), f.auto, int64(1), int64(0), int64(0), ""}}, nil
	}
	return f.scheduleFixture.QueryContext(ctx, q, args)
}
func (f *retentionFixture) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	switch {
	case q == auditInsert:
		if args[3].Value == "prune" {
			f.pruned = append(f.pruned, auditEvent{Actor: int(args[2].Value.(int64)), Object: args[5].Value.(string), Result: args[4].Value.(string), Automatic: args[6].Value.(bool)})
		}
	case strings.Contains(q, "JSON_SET(summary,'$.locked_by'"):
		f.entries[0].LockedBy = int(args[0].Value.(int64))
		f.entries[0].LockRevision = args[1].Value.(string)
	case strings.Contains(q, "SET last_ms="), strings.Contains(q, "'deleting'"):
	case strings.Contains(q, "'deleted_ms'"), strings.Contains(q, "'$.deleted_ms'"):
		f.deleted = args[2].Value.(string)
	default:
		return nil, errors.New("unexpected write")
	}
	return driver.RowsAffected(1), nil
}

func TestRetentionEndToEnd(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux archive mounts")
	}
	for _, scenario := range []string{"manual", "automatic", "opt-out", "stale", "newest-corrupt", "in-use", "inactive", "profile-changed", "no-success", "manual-only", "manual-trigger", "all", "wrong-trigger", "scope-changed", "locked-after-preview", "automatic-locked", "age-changed"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			files := filepath.Join(dir, "writer")
			reader := filepath.Join(dir, "reader")
			if err := os.Mkdir(files, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(files, reader); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(files)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if c, err := archiveCapacity(root); err != nil || c.Total == 0 {
				t.Fatal(err)
			}
			s, p, _ := trialEnvironmentFixture(t)
			p.Side = "source"
			p.Source.LiteSiteSnapshotUID = "33333333-2222-4333-8444-555555555555"
			s.instanceProfile = &p
			s.env = func(k string) string {
				return map[string]string{"SYSTEM_BACKUP_TRIAL_WRITE_DIR": files, "SYSTEM_BACKUP_TRIAL_READ_DIR": reader}[k]
			}
			f := &retentionFixture{scope: scheduledOnly, fingerprint: retryFingerprint(p), auto: scenario != "opt-out"}
			f.admin = scenario != "inactive"
			switch scenario {
			case "manual-only", "manual-trigger", "wrong-trigger":
				f.scope = manualOnly
			case "all":
				f.scope = allBackups
			}
			s.db = sql.OpenDB(f)
			defer s.db.Close()
			for _, n := range []int{3, 2, 1} {
				e := retentionEntry(n)
				if n == 2 || n == 1 && f.scope == manualOnly {
					e.Scheduled = 0
				}
				seal := func(b staging.Binding) staging.Receipt {
					part, err := staging.SealFile(t.Context(), root, b.Path, taskKey(make([]byte, 32), b.EnvelopeID), b, func(w io.Writer) error { _, err := io.WriteString(w, "data"); return err })
					if err != nil {
						t.Fatal(err)
					}
					return part
				}
				index, work := seal(binding(e.ID)), seal(liteBinding(e.ID))
				e.Digest = index.SHA256
				e.LiteDigest = work.SHA256
				e.Bytes = index.Size + work.Size
				raw, _ := json.Marshal(artifact{Receipt: index, Lite: &work})
				if err := root.WriteFile(e.ID+".receipt", raw, 0600); err != nil {
					t.Fatal(err)
				}
				f.entries = append(f.entries, e)
			}
			if scenario == "manual" {
				target := f.entries[0]
				const secret = "test-only-last-full"
				t.Setenv("JWT_SECRET", secret)
				router := gin.New()
				s.Register(router.Group("/api/v1"), trialTestUsers{})
				denied := func() {
					t.Helper()
					req := httptest.NewRequest("DELETE", "/api/v1/admin/system-backup/trial/history/"+target.ID, nil)
					token, err := utils.GenerateToken(utils.TokenClaims{UserID: 1, TokenType: "access"}, secret, time.Minute)
					if err != nil {
						t.Fatal(err)
					}
					req.Header.Set("Authorization", "Bearer "+token)
					req.Header.Set("If-Match", "\""+target.Digest+"\"")
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, req)
					if rec.Code != 409 || !strings.Contains(rec.Body.String(), "another_full_backup_required") || f.deleted != "" {
						t.Fatal(rec.Code, rec.Body.String(), f.deleted)
					}
				}
				for _, coverage := range []string{"partial", "", "full"} {
					f.entries[1].Coverage = coverage
					f.entries[2].Archive = "deleted"
					ok, err := s.hasOtherFull(t.Context(), profilePlacementID(p), target)
					if err != nil || ok != (coverage == "full") {
						t.Fatal(coverage, ok, err)
					}
					if !ok {
						denied()
					}
				}
				digest := f.entries[1].LiteDigest
				f.entries[1].LiteDigest = strings.Repeat("0", 64)
				denied()
				f.entries[1].LiteDigest = digest
				f.entries[2].Archive = ""
			}
			plan, err := s.retentionPreview(t.Context(), p, 1, f.days, strings.Repeat("d", 32), f.scope)
			if err != nil || len(plan.Items) < 1 || plan.Items[0].ID != f.entries[2].ID || plan.Bytes != f.entries[2].Bytes*int64(len(plan.Items)) {
				t.Fatal(plan, err)
			}
			token := plan.Token
			var trigger *Task
			want := "complete"
			switch scenario {
			case "automatic", "opt-out", "no-success":
				trigger = &Task{ID: f.entries[0].ID, Started: 3, Status: "succeeded", Readback: true, Scheduled: 3}
				if scenario == "opt-out" {
					want = "disabled"
				}
				if scenario == "no-success" {
					trigger.ID = "unknown"
					want = "blocked"
				}
			case "locked-after-preview":
				f.entries[2].LockedBy = 11
				want = "stale"
			case "age-changed":
				f.days = 1
				want = "stale"
			case "automatic-locked":
				f.entries[2].LockedBy = 11
				trigger = &Task{ID: f.entries[0].ID, Started: 3, Scheduled: 3}
			case "scope-changed":
				f.scope = allBackups
				want = "stale"
			case "manual-trigger":
				trigger = &Task{ID: f.entries[1].ID, Started: 2, Status: "succeeded", Readback: true}
			case "wrong-trigger":
				trigger = &Task{ID: f.entries[0].ID, Started: 3, Status: "succeeded", Readback: true, Scheduled: 3}
				want = "disabled"
			case "stale":
				token = "old"
				want = "stale"
			case "newest-corrupt":
				if err := root.Remove(liteBinding(f.entries[0].ID).Path); err != nil {
					t.Fatal(err)
				}
				want = "blocked"
			case "in-use":
				s.archiveMu.RLock()
				defer s.archiveMu.RUnlock()
				want = "busy"
			case "inactive":
				want = "unauthorized"
			case "profile-changed":
				f.fingerprint = "bad"
				want = "disabled"
			}
			count, result := s.executeRetention(t.Context(), p, 1, token, trigger)
			expected := 0
			if want == "complete" && scenario != "automatic-locked" {
				expected = 1
				if scenario == "all" {
					expected = 2
				}
			}
			if result != want || count != expected || (expected > 0 && f.deleted != f.entries[3-expected].ID) {
				t.Fatalf("want %s got %s (%d, %s)", want, result, count, f.deleted)
			}
			if len(f.pruned) != expected {
				t.Fatalf("cleanup audit count: %d, want %d", len(f.pruned), expected)
			}
			for i, event := range f.pruned {
				if event.Actor != 1 || event.Automatic != (trigger != nil) || event.Object != f.entries[2-i].ID || event.Result != "succeeded" {
					t.Fatalf("cleanup audit: %+v", event)
				}
			}
			for i, e := range f.entries {
				_, err := root.Lstat(e.ID + ".receipt")
				if errors.Is(err, os.ErrNotExist) != (i >= 3-expected) {
					t.Fatalf("unexpected receipt removal %d", i)
				}
			}
		})
	}
}

func TestRetentionScopes(t *testing.T) {
	for _, tc := range []struct {
		scope         retentionScope
		count, remove int
	}{{scheduledOnly, 1, 0}, {manualOnly, 2, 1}, {allBackups, 3, 2}, {"unknown", 0, 0}} {
		var plan retentionPlan
		for i := 3; i > 0; i-- {
			e := retentionEntry(i)
			if i != 3 {
				e.Scheduled = 0
			}
			plan.add(e, 1, tc.scope)
		}
		if plan.Count != tc.count || len(plan.remove) != tc.remove {
			t.Fatalf("%s: %+v", tc.scope, plan)
		}
	}
	for _, mode := range []string{"selected", "team", "all"} {
		e := retentionEntry(1)
		e.Scheduled = 0
		e.Mode = mode
		e.LiteDigest = ""
		if !eligibleForRetention(e, manualOnly) || eligibleForRetention(e, scheduledOnly) {
			t.Fatal(mode)
		}
		e.Scheduled = -1
		if eligibleForRetention(e, allBackups) {
			t.Fatal("negative timestamp accepted")
		}
	}
}

func TestRetentionScopeAPI(t *testing.T) {
	const secret = "test-only-retention"
	t.Setenv("JWT_SECRET", secret)
	s, _ := scheduleService(t)
	e := retentionEntry(1)
	e.Scheduled = 0
	f := &retentionFixture{scope: scheduledOnly, fingerprint: retryFingerprint(*s.instanceProfile), entries: []historyEntry{retentionEntry(3), retentionEntry(2), e}}
	s.db.Close()
	s.db = sql.OpenDB(f)
	r := gin.New()
	s.Register(r.Group("/api/v1"), trialTestUsers{})
	const preview = "/retention/preview"
	const prefix = `{"revision":"dddddddddddddddddddddddddddddddd","keep_count":1`
	for _, tc := range []struct {
		user        int
		path, body  string
		want, count int
	}{
		{2, preview, prefix + `,"scope":"all"}`, 403, 0},
		{1, preview, prefix + `}`, 200, 2},
		{1, preview, prefix + `,"scope":"manual"}`, 200, 1},
		{1, preview, prefix + `,"scope":"all"}`, 200, 3},
		{1, preview, prefix + `,"scope":"invalid"}`, 400, 0},
		{1, preview, prefix + `,"keep_days":-1}`, 400, 0},
		{1, "/retention", prefix + `,"keep_days":3651,"warning_pct":80,"automatic":false}`, 400, 0},
		{1, "/retention", prefix + `,"scope":"invalid","warning_pct":80,"automatic":false}`, 400, 0},
		{1, "/retention", prefix + `,"scope":"all","warning_pct":80,"automatic":true}`, 400, 0},
	} {
		method := "POST"
		if tc.path == "/retention" {
			method = "PUT"
		}
		req := httptest.NewRequest(method, "/api/v1/admin/system-backup/trial"+tc.path, strings.NewReader(tc.body))
		tok, err := utils.GenerateToken(utils.TokenClaims{UserID: tc.user, TokenType: "access"}, secret, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var plan retentionPlan
		if rec.Code != tc.want || tc.want == 200 && (json.Unmarshal(rec.Body.Bytes(), &plan) != nil || plan.Count != tc.count || len(plan.Items) != tc.count-1) {
			t.Fatalf("%+v: %d %s", tc, rec.Code, rec.Body.String())
		}
	}
}

func TestMinimumAgeAndLocks(t *testing.T) {
	p := retentionPlan{cutoff: 3}
	for n := 5; n > 0; n-- {
		e := retentionEntry(n)
		if n == 5 || n == 1 {
			e.LockedBy = 7
		}
		p.add(e, 1, allBackups)
	}
	// #5 and #1 are locked, #4 is the newest unlocked copy, #3 is
	// too recent, #2 is exactly old enough based on its completion.
	if p.Count != 5 || p.Locked != 2 || p.Recent != 1 || len(p.retained) != 1 || p.retained[0].Started != 4 || len(p.remove) != 1 || p.remove[0].Started != 2 {
		t.Fatalf("unexpected plan %+v", p)
	}
}
func TestArchiveFileUsage(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	id := retentionEntry(1).ID
	for _, name := range []string{id + ".trial", id + ".lite", id + ".receipt", id + ".tmp", "unrelated.trial"} {
		if err := root.WriteFile(name, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if got := archiveUsage(t.Context(), root); got == nil || *got != 12 {
		t.Fatal(got)
	}
	if err := root.Mkdir(retentionEntry(2).ID+".trial", 0700); err != nil {
		t.Fatal(err)
	}
	if archiveUsage(t.Context(), root) != nil {
		t.Fatal("invalid file reported as known usage")
	}
}

func TestArchiveLockAPI(t *testing.T) {
	const secret = "test-only-archive"
	t.Setenv("JWT_SECRET", secret)
	s, _ := scheduleService(t)
	e := retentionEntry(1)
	f := &retentionFixture{entries: []historyEntry{e}, scope: allBackups}
	s.db.Close()
	s.db = sql.OpenDB(f)
	r := gin.New()
	s.Register(r.Group("/api/v1"), trialTestUsers{})
	do := func(user int, body string, want int) {
		t.Helper()
		method, path := "PUT", "/api/v1/admin/system-backup/trial/history/"+e.ID
		if body == "" {
			method = "DELETE"
		} else {
			path += "/lock"
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		tok, err := utils.GenerateToken(utils.TokenClaims{UserID: user, TokenType: "access"}, secret, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("If-Match", "\""+e.Digest+"\"")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("body %s: expected %d got %d", body, want, rec.Code)
		}
	}
	const lock = `{"locked":true}`
	do(2, lock, 403)
	do(1, `{}`, 400)
	s.archiveMu.Lock()
	do(1, lock, 409)
	s.archiveMu.Unlock()
	do(1, lock, 200)
	if f.entries[0].LockedBy != 1 {
		t.Fatal("lock not stored")
	}
	do(1, "", 409)
	do(1, `{"locked":false}`, 409)
	do(1, `{"locked":false,"revision":"`+f.entries[0].LockRevision+`"}`, 200)
	if f.entries[0].LockedBy != 0 {
		t.Fatal("lock not released")
	}
	f.entries[0].Archive = "deleting"
	do(1, `{"locked":true,"revision":"`+f.entries[0].LockRevision+`"}`, 409)
}
