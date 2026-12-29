package systembackuptrial

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOffsiteVersionedDelivery(t *testing.T) {
	id := strings.Repeat("1", 32)
	p := trialEnvironment{Side: "source", DeferredTarget: true, Source: trialPlacement{Cluster: "site", Namespace: "trial", ArtifactClaim: "archive", OffsiteSecret: "offsite"}}
	bundle, receipt, _ := deliveryFixture(t, p, id, "offsite test payload")
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err = receiveDelivery(t.Context(), root, p, bytes.NewReader(bundle)); err != nil {
		t.Fatal(err)
	}
	e := historyEntry{ID: id, BackupID: id, Mode: "all", Kind: "backup", Started: 3, Finished: 5, Status: "succeeded", Verified: true, Bytes: receipt.Size, Digest: receipt.SHA256,
		Offsite: &offsiteCopy{Binding: offsiteBinding(p), Status: "pending"}}
	if eligibleForRetention(e, allBackups) {
		t.Fatal("pending copy eligible")
	}
	key := offsiteKey(p, id)
	var puts atomic.Int32
	var mode atomic.Value
	mode.Store("ok")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" || r.TLS == nil {
			t.Error("missing authentication or TLS")
		}
		if r.Method == "GET" && r.URL.Query().Has("versioning") {
			status := "Enabled"
			if mode.Load() == "disabled" {
				status = "Suspended"
			}
			fmt.Fprintf(w, "<VersioningConfiguration><Status>%s</Status></VersioningConfiguration>", status)
			return
		}
		if r.URL.Path != "/backup-test/"+key {
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Last-Modified", "Tue, 10 Nov 2026 12:00:00 GMT")
		w.Header().Set("ETag", "\"etag\"")
		w.Header().Set("x-amz-version-id", "version-1")
		switch r.Method {
		case "PUT":
			puts.Add(1)
			data, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(data, bundle) {
				t.Errorf("wrong delivery bytes %d vs %d, %v", len(data), len(bundle), err)
			}
		case "HEAD", "GET":
			if r.URL.Query().Get("versionId") != "version-1" {
				t.Error("read unpinned version")
			}
			if mode.Load() == "missing" {
				w.WriteHeader(404)
				return
			}
			if mode.Load() == "wrong-version" {
				w.Header().Set("x-amz-version-id", "version-2")
			}
			data := bytes.Clone(bundle)
			if mode.Load() == "corrupt" {
				data[50] ^= 1
			}
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			if r.Method == "GET" {
				w.Write(data)
			}
		default:
			t.Errorf("unexpected %s", r.Method)
		}
	}))
	defer server.Close()
	config := filepath.Join(t.TempDir(), "config.json")
	data, _ := json.Marshal(map[string]string{"endpoint": strings.TrimPrefix(server.URL, "https://"), "region": "us-east-1", "bucket": "backup-test", "access_key": "example", "secret_key": "only-for-local-test"})
	if err := os.WriteFile(config, data, 0600); err != nil {
		t.Fatal(err)
	}
	s := New(func(k string) string {
		if strings.HasSuffix(k, "READ_DIR") {
			return root.Name()
		}
		if strings.HasSuffix(k, "OFFSITE_CONFIG_FILE") {
			return config
		}
		return ""
	})
	s.instanceProfile = &p
	store, err := s.configuredOffsite(t.Context(), p, server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range []string{"disabled", "corrupt", "wrong-version", "missing"} {
		mode.Store(failure)
		result := s.copyOffsite(t.Context(), p, e, store)
		e.Offsite = &result
		if result.Status != "failed" || eligibleForRetention(e, allBackups) || s.removeHistoryArchive(t.Context(), storage{}, e, "", 1) == nil {
			t.Fatalf("unprotected after %s", failure)
		}
		if failure == "disabled" && puts.Load() != 0 {
			t.Fatal("uploaded to unversioned bucket")
		}
	}
	mode.Store("ok")
	// Recreate the service from durable history as after a restart. The first
	// lease is held by another replica. The second must publish exactly once.
	queue := &copyFixture{entry: e}
	worker := New(s.env)
	worker.db = sql.OpenDB(queue)
	defer worker.db.Close()
	start := puts.Load()
	if err := worker.copyNext(t.Context(), p, server.Client().Transport); err != nil || puts.Load() != start {
		t.Fatal("copied without lease", err)
	}
	queue.available = true
	if err := worker.copyNext(t.Context(), p, server.Client().Transport); err != nil || puts.Load() != start+1 {
		t.Fatal("restart failed", err)
	}
	result := *queue.entry.Offsite
	e.Offsite = &result
	if result.Status != "verified" || result.SHA256 != sourceMaterialSHA256(bundle) || !eligibleForRetention(e, allBackups) || !store.hasVersion(t.Context(), key, &result) {
		t.Fatalf("invalid receipt %+v", result)
	}
	mode.Store("missing")
	if store.hasVersion(t.Context(), key, &result) {
		t.Fatal("missing remote version passed deletion check")
	}
	before := puts.Load()
	e.Digest = strings.Repeat("0", 64)
	if s.copyOffsite(t.Context(), p, e, store).Status != "failed" || puts.Load() != before {
		t.Fatal("changed archive uploaded")
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	queue.entry.Offsite = &offsiteCopy{Status: "pending", Binding: offsiteBinding(p)}
	worker.task = &Task{ID: id, Status: "succeeded"}
	if err := worker.copyNext(t.Context(), p, nil); err != nil || queue.entry.Offsite.Status != "failed" || queue.entry.Offsite.RetryAfter <= time.Now().UnixMilli() || worker.task.Offsite.Status != "failed" || worker.task.Status != "succeeded" {
		t.Fatal("missing configuration must schedule retry without changing local success", err)
	}
	if s.offsiteAvailable(t.Context(), e) {
		t.Fatal("missing configuration permitted cleanup")
	}
	var exported bytes.Buffer
	if err := s.ExportDeferred(t.Context(), id, &exported); err != nil || !bytes.Equal(exported.Bytes(), bundle) {
		t.Fatal("local export damaged")
	}
}

type copyFixture struct {
	scheduleFixture
	entry     historyEntry
	available bool
	lease     int64
}

func (f *copyFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *copyFixture) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(q, copyDue) {
		return nil, errConfig
	}
	b, _ := json.Marshal(f.entry)
	return &scheduleRow{[]string{"task_id", "summary"}, []driver.Value{f.entry.ID, b}}, nil
}
func (f *copyFixture) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(q, copyDue) {
		if !f.available {
			return driver.RowsAffected(0), nil
		}
		f.lease = args[0].Value.(int64)
	} else if f.lease == 0 || f.lease != args[3].Value || args[2].Value != f.entry.ID {
		return nil, errConfig
	} else {
		var result offsiteCopy
		if err := json.Unmarshal([]byte(args[0].Value.(string)), &result); err != nil {
			return nil, err
		}
		f.entry.Offsite = &result
	}
	return driver.RowsAffected(1), nil
}
