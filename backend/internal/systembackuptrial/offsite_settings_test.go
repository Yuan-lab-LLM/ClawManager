package systembackuptrial

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestManagedOffsite(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var mu sync.Mutex
	var data []byte
	enabled := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Query().Has("versioning") {
			status := "Suspended"
			if enabled {
				status = "Enabled"
			}
			io.WriteString(w, "<VersioningConfiguration><Status>"+status+"</Status></VersioningConfiguration>")
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/connection-test.txt") {
			t.Error("unexpected path")
		}
		w.Header().Set("x-amz-version-id", "v1")
		w.Header().Set("Last-Modified", "Tue, 10 Nov 2026 12:00:00 GMT")
		w.Header().Set("ETag", "\"test\"")
		switch r.Method {
		case "PUT":
			data, _ = io.ReadAll(r.Body)
		case "GET":
			if r.URL.Query().Get("versionId") != "v1" {
				t.Error("wrong version")
			}
			w.Write(data)
		default:
			t.Error(r.Method)
		}
	}))
	defer server.Close()
	p := trialEnvironment{Side: "source", Source: trialPlacement{Namespace: "site", OffsiteSecret: "settings", OffsiteEndpoint: strings.TrimPrefix(server.URL, "https://")}}
	sec := &core.Secret{ObjectMeta: meta.ObjectMeta{Name: "settings", Namespace: "site", ResourceVersion: "42", UID: "first", Annotations: map[string]string{offsiteOwner: "site"}}, Type: core.SecretTypeOpaque, Data: map[string][]byte{"config.json": []byte(`{"enabled":false}`)}}
	client := fake.NewSimpleClientset(sec)
	s := New(func(string) string { return "" })
	s.instanceProfile = &p
	s.offsiteSecrets = func(ns string) (offsiteSecrets, error) { return client.CoreV1().Secrets(ns), nil }
	if store, err := s.configuredOffsite(t.Context(), p, nil); err != nil || store.client != nil {
		t.Fatal("expected local only")
	}
	req := func(method, body string, want int) offsiteView {
		t.Helper()
		res := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(res)
		c.Request = httptest.NewRequest(method, "/offsite", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		s.manageOffsite(c, server.Client().Transport)
		if res.Code != want || strings.Contains(res.Body.String(), "private") || strings.Contains(res.Body.String(), "access_key") {
			t.Fatalf("unexpected response %d %s", res.Code, res.Body)
		}
		var v offsiteView
		if want == 200 && json.Unmarshal(res.Body.Bytes(), &v) != nil {
			t.Fatal("invalid response")
		}
		return v
	}
	if v := req("GET", "", 200); !v.Managed || v.Enabled || v.Revision != "42" {
		t.Fatal(v)
	}
	body := `{"bucket":"archive-test","region":"us-east-1","revision":"42","access_key":"private-id","secret_key":"private-secret"}`
	req("PUT", strings.Replace(body, "42", "41", 1), 409)
	req("POST", strings.Replace(body, "{", `{"endpoint":"other",`, 1), 400)
	req("PUT", body, 422)
	mu.Lock()
	enabled = true
	mu.Unlock()
	if v := req("POST", body, 200); !v.Verified || v.Enabled {
		t.Fatal("test should not save")
	}
	if req("GET", "", 200).Enabled {
		t.Fatal("settings changed on test")
	}
	if v := req("PUT", body, 200); !v.Enabled || !v.Verified {
		t.Fatal("failed to enable")
	}
	if store, err := s.configuredOffsite(t.Context(), p, nil); err != nil || store.bucket != "archive-test" {
		t.Fatal("worker missing new bucket")
	}
	req("POST", "{}", 200)
	req("PUT", strings.Replace(body, "archive-test", "different", 1), 400)
	req("PUT", strings.Replace(body, "private-id", "private-next", 1), 200)
	current, err := client.CoreV1().Secrets("site").Get(t.Context(), "settings", meta.GetOptions{})
	if err != nil || !strings.Contains(string(current.Data["config.json"]), "private-next") {
		t.Fatal("rotation failed")
	}
	current.Annotations = nil
	if _, err = client.CoreV1().Secrets("site").Update(t.Context(), current, meta.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	req("GET", "", 503)
	p.Side = "target"
	req("GET", "", 404)
	req("PUT", body, 404)
}

func TestRecoverySettingsRequireDedicatedSecretAndOnlyListVersionsOnEmptyStore(t *testing.T) {
	p := trialEnvironment{Side: "target", Target: trialPlacement{Namespace: "recovery", ServiceAccount: "manager", KeySecret: "key"}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || !r.URL.Query().Has("versions") || r.URL.Query().Get("prefix") != recoveryPrefix(p) {
			t.Error("unexpected recovery store access")
		}
		io.WriteString(w, "<ListVersionsResult/>")
	}))
	defer server.Close()
	sec := &core.Secret{ObjectMeta: meta.ObjectMeta{Name: "reader", Namespace: "recovery", ResourceVersion: "42", UID: "reader-1", Annotations: map[string]string{offsiteOwner: "recovery"}}, Type: core.SecretTypeOpaque, Data: map[string][]byte{"config.json": []byte(`{"enabled":false}`)}}
	client := fake.NewSimpleClientset(sec)
	values := map[string]string{"SYSTEM_BACKUP_TRIAL_RECOVERY_ENDPOINT": strings.TrimPrefix(server.URL, "https://"), "SYSTEM_BACKUP_TRIAL_RECOVERY_SECRET": "key"}
	s := New(func(k string) string { return values[k] })
	s.instanceProfile = &p
	if s.recoveryConfigured(p) {
		t.Fatal("shared Secret accepted")
	}
	values["SYSTEM_BACKUP_TRIAL_RECOVERY_SECRET"] = "reader"
	s.offsiteSecrets = func(ns string) (offsiteSecrets, error) { return client.CoreV1().Secrets(ns), nil }
	request := func(method, body string, want int) {
		t.Helper()
		res := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(res)
		c.Request = httptest.NewRequest(method, "/offsite", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		s.manageOffsite(c, server.Client().Transport)
		if res.Code != want || strings.Contains(res.Body.String(), "private") {
			t.Fatal(res.Code)
		}
	}
	body := `{"bucket":"archive-test","region":"us-east-1","revision":"42","access_key":"private-id","secret_key":"private-secret"}`
	request("PUT", strings.Replace(body, "42", "41", 1), 409)
	request("POST", body, 200)
	request("PUT", body, 200)
	request("GET", "", 200)
	request("POST", "{}", 200)
	values["SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID"] = strings.Repeat("1", 32)
	request("GET", "", 404)
}

type setupDB struct{ scheduleFixture }

func (f *setupDB) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *setupDB) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if q != "SELECT DATABASE(), @@server_uuid" {
		return nil, errConfig
	}
	return &scheduleRow{[]string{"database", "uuid"}, []driver.Value{"cm_site", "11111111-2222-4333-8444-555555555555"}}, nil
}
func TestDiscoverOnlyFreshSite(t *testing.T) {
	env := map[string]string{}
	s := New(func(k string) string { return env[k] })
	s.db = sql.OpenDB(&setupDB{})
	defer s.db.Close()
	res := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(res)
	c.Request = httptest.NewRequest("GET", "/environment/discovery", nil)
	s.discoverSource(c)
	if res.Code != 200 || !strings.Contains(res.Body.String(), "cm_site") || !strings.Contains(res.Body.String(), "migration_catalog_sha256") {
		t.Fatal(res.Code, res.Body)
	}
	for _, k := range []string{"KEY_FILE", "ENVIRONMENT_PROFILE_FILE", "RESTORE_NAMESPACE", "SOURCE_DSN_FILE", "RUNTIME_BACKUP_ID"} {
		env["SYSTEM_BACKUP_TRIAL_"+k] = "private"
		if s.canDiscover() {
			t.Fatal("offered setup on configured site", k)
		}
		clear(env)
	}
}
