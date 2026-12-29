//go:build linux

package systembackuptrial

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appdb "clawreef/internal/db"
	"github.com/go-sql-driver/mysql"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// Run the two phases in different disposable pods with fresh loopback MySQL.
// The source uses real mounted PVCs. Only the preparation Secret store is
// simulated so the test never provisions credentials in a shared namespace.
func TestDeferredSiteMySQL(t *testing.T) {
	phase := os.Getenv("TRIAL_DEFERRED_PHASE")
	if phase == "" {
		t.Skip("requires disposable local MySQL and mounted drill volumes")
	}
	if phase != "source" && phase != "target" {
		t.Fatal("invalid drill phase")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	work := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(work, name)
		if err := os.WriteFile(p, data, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	read := func(name string) []byte {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	settings := map[string]string{}
	s := New(func(name string) string {
		if v, ok := settings[strings.TrimPrefix(name, "SYSTEM_BACKUP_TRIAL_")]; ok {
			return v
		}
		return os.Getenv(name)
	})
	p, err := s.environmentProfile()
	if err != nil || !p.DeferredTarget || p.Side != phase || p.Job != nil || !p.Source.validLiveWorkspace() {
		t.Fatal("expected a deferred Lite drill registration", err)
	}
	cfg := mysql.NewConfig()
	cfg.User = "root"
	cfg.Passwd = strings.TrimSpace(string(read(os.Getenv("TRIAL_DEFERRED_PASSWORD_FILE"))))
	cfg.Net = "tcp"
	cfg.Addr = "127.0.0.1:3306"
	db, err := openTrialMySQL(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var uuid string
	if err := db.QueryRowContext(ctx, "SELECT @@server_uuid").Scan(&uuid); err != nil {
		t.Fatal(err)
	}
	cfg.DBName = "cm_drill_trial_" + phase + "_" + newID()[:12]
	if _, err := db.ExecContext(ctx, "CREATE DATABASE "+cfg.DBName); err != nil {
		t.Fatal(err)
	}
	owner, err := openTrialMySQL(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	catalog, err := appdb.EmbeddedMigrationCatalog()
	if err != nil {
		t.Fatal(err)
	}
	settings["PREPARE_MIGRATION_CATALOG_SHA256"] = catalog.Hash
	settings["PREPARE_DATABASE"] = cfg.DBName
	settings["PREPARE_ACCOUNT_HOST"] = "%"
	settings["PREPARE_OWNER_DSN_FILE"] = write("owner", []byte(cfg.FormatDSN()))
	local := p.local()
	client := fake.NewSimpleClientset().CoreV1()
	secrets := client.Secrets(local.Namespace)
	for _, name := range []string{local.KeySecret, local.SourceReadSecret, local.RestoreWriteSecret, local.RestoreReadSecret, local.RuntimeSecret} {
		if name == "" {
			continue
		}
		item := &core.Secret{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: local.Namespace, UID: "test", Annotations: map[string]string{trialMaterialOwner: local.Namespace}}, Type: core.SecretTypeOpaque}
		if phase == "target" && name == local.KeySecret {
			item.Data = map[string][]byte{"key": read(os.Getenv("TRIAL_DEFERRED_ESCROW"))}
		}
		if _, err := secrets.Create(ctx, item, meta.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if phase == "source" {
		settings["SOURCE_UUID"] = uuid
		if err := appdb.ApplyPinnedMigrations(ctx, owner, appdb.MigrationTarget{ServerUUID: uuid, Database: cfg.DBName, CatalogSHA256: catalog.Hash}); err != nil {
			t.Fatal(err)
		}
	} else {
		if os.Getenv("SYSTEM_BACKUP_TRIAL_SOURCE_DSN_FILE") != "" || s.value("SOURCE_UUID") == "" || uuid == s.value("SOURCE_UUID") {
			t.Fatal("target must be independent of source")
		}
		settings["RESTORE_UUID"] = uuid
	}
	key, err := ensureTrialKey(ctx, p, client)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(key)
	if err := s.prepareStorage(ctx, p, key); err != nil {
		t.Fatal(err)
	}
	if err := s.prepareMySQL(ctx, p, secrets); err != nil {
		t.Fatal(err)
	}
	for label, name := range map[string]string{"SOURCE": local.SourceReadSecret, "RESTORE": local.RestoreWriteSecret, "RESTORE_READ": local.RestoreReadSecret, "RUNTIME": local.RuntimeSecret, "KEY": local.KeySecret} {
		if name == "" {
			continue
		}
		item, err := secrets.Get(ctx, name, meta.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if label == "KEY" {
			settings["KEY_FILE"] = write("key", item.Data["key"])
			if phase == "source" {
				f, e := os.OpenFile(os.Getenv("TRIAL_DEFERRED_ESCROW"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if e != nil {
					t.Fatal(e)
				}
				_, e = f.Write(item.Data["key"])
				if f.Close() != nil || e != nil {
					t.Fatal("failed to escrow key")
				}
			}
		} else {
			settings[label+"_DSN_FILE"] = write(label, item.Data["dsn"])
		}
	}
	t.Log("prepared", phase, uuid)
	if phase == "source" {
		runDeferredCapture(t, ctx, s, owner, p)
		return
	}
	runDeferredRestore(t, ctx, s, p)
}

func runDeferredCapture(t *testing.T, ctx context.Context, s *Service, owner *sql.DB, p trialEnvironment) {
	exec := func(q string, params ...any) {
		if _, err := owner.ExecContext(ctx, q, params...); err != nil {
			t.Fatal(err)
		}
	}
	for i, kind := range []string{"hermes", "openclaw", "opencode"} {
		exec("INSERT INTO users(id,username,email,password_hash,role,is_active) VALUES (?,?,?,'fixture-hash','admin',1)", 10001+i, kind, kind+"@example.invalid")
		exec("INSERT INTO user_quotas(user_id) VALUES (?)", 10001+i)
		exec("INSERT INTO instances(id,user_id,name,type,status,instance_mode,cpu_cores,memory_gb,disk_gb,os_type,os_version) VALUES (?,?,?,?,'stopped','lite',1,2,4,'ubuntu','24.04')", 20001+i, 10001+i, kind, kind)
	}
	s.SetDatabase(owner)
	if reasons := s.backupReadiness(ctx); len(reasons) > 0 {
		t.Fatal(reasons)
	}
	due := time.Now().Add(2 * time.Second)
	exec("INSERT INTO trial_backup_schedules(placement_id,revision,profile_sha256,actor_id,enabled,clock_time,weekday_no,next_ms) VALUES (?,?,?,10001,1,?,-1,?)", profilePlacementID(p), newID(), retryFingerprint(p), due.In(time.FixedZone("UTC+8", 8*3600)).Format("15:04"), due.UnixMilli())
	poll, stop := context.WithCancel(ctx)
	defer stop()
	go s.RunBackupSchedule(poll)
	for ctx.Err() == nil {
		time.Sleep(time.Second)
		s.mu.Lock()
		var task Task
		if s.task != nil {
			task = *s.task
		}
		s.mu.Unlock()
		if task.Status == "" || task.Status == "running" {
			continue
		}
		if task.Status != "succeeded" || !task.LiveWorkspace || task.Scheduled != due.UnixMilli() || !task.Readback || task.Counts["instances"] != 3 {
			t.Fatal(task.Stage, task.Status, task.Error, task.Counts)
		}
		if p.Source.OffsiteSecret != "" {
			if task.Offsite == nil || task.HistoryError {
				t.Fatal("copy was not queued durably")
			}
			if task.Offsite.Status == "pending" {
				continue
			}
			if !task.Offsite.ready() {
				t.Fatal("offsite verification failed")
			}
			var raw []byte
			var e historyEntry
			if err := owner.QueryRowContext(ctx, "SELECT summary FROM trial_backup_history WHERE placement_id=? AND task_id=?", profilePlacementID(p), task.ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if json.Unmarshal(raw, &e) != nil || e.Offsite == nil || *e.Offsite != *task.Offsite || !s.offsiteAvailable(ctx, e) {
				t.Fatal("verified version unavailable or receipt was not persisted")
			}
			t.Log("offsite", offsiteKey(p, task.ID), e.Offsite.Version, e.Offsite.Size, e.Offsite.SHA256)
		}
		t.Log("captured", task.ID, task.Progress.Completed, task.ArchiveBytes)
		return
	}
	t.Fatal(ctx.Err())
}

func runDeferredRestore(t *testing.T, ctx context.Context, s *Service, p trialEnvironment) {
	id := os.Getenv("TRIAL_DEFERRED_ID")
	if !taskID.MatchString(id) {
		t.Fatal("invalid backup id")
	}
	root, err := os.OpenRoot(os.Getenv("TRIAL_DEFERRED_IMPORT"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var req *http.Request
	if config := os.Getenv("TRIAL_DEFERRED_READER"); config != "" {
		if os.Getenv("TRIAL_DEFERRED_BUNDLE") != "" || s.value("OFFSITE_CONFIG_FILE") != "" {
			t.Fatal("offsite drill requires independent reader and no local bundle")
		}
		var reader offsiteConfig
		raw, err := os.ReadFile(config)
		if err != nil || !decodeDeliveryJSON(raw, &reader) {
			t.Fatal("invalid reader")
		}
		store, err := reader.store(nil)
		if err != nil {
			t.Fatal(err)
		}
		rows, _, err := store.recoveryPage(ctx, p, "drill", "")
		if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].Version != os.Getenv("TRIAL_DEFERRED_VERSION") {
			t.Fatal("expected a dedicated drill bucket and exact source version", err)
		}
		stream, err := store.openRecovery(ctx, p, rows[0].recoveryPick)
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		digest := sha256.New()
		req = httptest.NewRequestWithContext(ctx, http.MethodPost, "/delivery", io.TeeReader(stream, digest))
		req.ContentLength = rows[0].Size
		serveDrillImport(t, root, p, req)
		if fmt.Sprintf("%x", digest.Sum(nil)) != os.Getenv("TRIAL_DEFERRED_SHA256") {
			t.Fatal("delivery digest mismatch")
		}
		t.Log("independent version and delivery digest verified")
	} else {
		f, err := os.Open(os.Getenv("TRIAL_DEFERRED_BUNDLE"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		req = httptest.NewRequestWithContext(ctx, http.MethodPost, "/delivery", f)
		req.ContentLength = info.Size()
		serveDrillImport(t, root, p, req)
	}
	pre := s.checkRestoreArtifact(ctx, id)
	finishDrillRestore(t, ctx, s, p, id, pre)
}

func serveDrillImport(t *testing.T, root *os.Root, p trialEnvironment, req *http.Request) {
	t.Helper()
	req.Header.Set("Content-Type", transferMediaType)
	res := httptest.NewRecorder()
	artifactImporter(root, p).ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatal("import", res.Code)
	}
}

func finishDrillRestore(t *testing.T, ctx context.Context, s *Service, p trialEnvironment, id string, pre restorePreflight) {
	t.Helper()
	if !pre.Readback || pre.Missing != "" || pre.Counts["instances"] != 3 {
		t.Fatal("preflight", pre.Readback, pre.Missing, pre.Counts)
	}
	t.Log("import and preflight verified", id)
	task := Task{ID: newID(), BackupID: id, expectedCiphertextSHA256: pre.CiphertextSHA256}
	if err := s.restore(ctx, &task); err != nil {
		t.Fatal(task.Stage, err)
	}
	if !task.Readback || task.Counts["instances"] != 3 {
		t.Fatal("readback failed")
	}
	reader, _, err := s.checkedRestoreReader(ctx, p.Target)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var n int
	if err := reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM instances WHERE status='stopped' AND instance_mode='lite' AND id=user_id+10000").Scan(&n); err != nil || n != 3 {
		t.Fatal("restored owners", n, err)
	}
	marker := os.Getenv("TRIAL_DEFERRED_MARKER")
	if marker == "" || filepath.Base(marker) != marker {
		t.Fatal("missing marker")
	}
	for i, kind := range []string{"hermes", "openclaw", "opencode"} {
		rel := fmt.Sprintf("%s/user-%d/instance-%d/home/workspace/%s", kind, 10001+i, 20001+i, marker)
		content, err := os.ReadFile(filepath.Join(s.value("WORKSPACE_FILES_TARGET_ROOT"), rel))
		if err != nil || string(content) != fmt.Sprintf("schedule-workspace-%d-revision-2", i+1) {
			t.Fatal("unexpected workspace", kind, err)
		}
		t.Log("restored", kind, 20001+i, "revision 2")
	}
}
