package systembackuptrial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	domain "clawreef/internal/systembackuptrial/records"
	"clawreef/internal/utils"
	"github.com/gin-gonic/gin"
	batch "k8s.io/api/batch/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
	"k8s.io/client-go/rest"
)

func trialEnvironmentFixture(t *testing.T) (*Service, trialEnvironment, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "environment.json")
	source := trialPlacement{
		Cluster: "fixture", Namespace: "cm-drill-source", Image: "test.registry/clawmanager@sha256:" + strings.Repeat("a", 64),
		ServiceAccount: "source-api", ArtifactClaim: "export", KeySecret: "source-key", SourceReadSecret: "source-reader",
	}
	target := source
	target.Namespace, target.ServiceAccount, target.ArtifactClaim = "cm-drill-target", "target-api", "import"
	target.KeySecret, target.SourceReadSecret = "target-key", ""
	target.RestoreReadSecret, target.RestoreWriteSecret = "target-reader", "target-writer"
	target.InstanceStorageClass, target.WorkspaceClaim = "trial", "restored-workspaces"
	profile := trialEnvironment{
		Revision: "fixture-v1", Side: "target", Source: source, Target: target,
		Job: &trialJob{Name: "prepare-trial-v1", UID: "11111111-2222-4333-8444-555555555555"},
	}
	data, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"SYSTEM_BACKUP_TRIAL_ENVIRONMENT_PROFILE_FILE": file,
		"SYSTEM_BACKUP_TRIAL_RESTORE_NAMESPACE":        target.Namespace,
		"SYSTEM_BACKUP_TRIAL_RESTORE_STORAGE_CLASS":    target.InstanceStorageClass,
	}
	return New(func(key string) string { return env[key] }), profile, file
}

func TestTrialEnvironmentRejectsInvalidRegistration(t *testing.T) {
	service, profile, file := trialEnvironmentFixture(t)
	for _, tc := range []struct {
		name   string
		change func(*trialEnvironment) []byte
	}{
		{"unknown credential value", func(p *trialEnvironment) []byte {
			raw, _ := json.Marshal(p)
			return append(raw[:len(raw)-1], []byte(`,"credential_value":"fixture-only"}`)...)
		}},
		{"same namespace", func(p *trialEnvironment) []byte { p.Source.Namespace = p.Target.Namespace; return nil }},
		{"target outside isolation", func(p *trialEnvironment) []byte { p.Target.Namespace = "default"; p.Side = "source"; return nil }},
		{"target namespace differs from restore", func(p *trialEnvironment) []byte { p.Target.Namespace = "cm-drill-other"; return nil }},
		{"shared database credentials", func(p *trialEnvironment) []byte { p.Target.RestoreReadSecret = p.Target.RestoreWriteSecret; return nil }},
		{"image not pinned", func(p *trialEnvironment) []byte { p.Target.Image = "test.registry/clawmanager:latest"; return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := profile
			data := tc.change(&p)
			if data == nil {
				data, _ = json.Marshal(p)
			}
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
			state := service.environment(context.Background(), false)
			if state.State != "invalid" || state.Profile != nil || state.missing("target") == "" {
				t.Fatalf("invalid registration was exposed or allowed: %+v", state)
			}
		})
	}
}

func TestTrialProRequiresRegisteredTargetAndMountedVolume(t *testing.T) {
	for _, runtime := range []string{"hermes", "opencode", "openclaw", "deepseek-harness"} {
		t.Run(runtime, func(t *testing.T) { checkTrialProVolume(t, runtime) })
	}
}

func checkTrialProVolume(t *testing.T, runtime string) {
	t.Helper()
	service, profile, file := trialEnvironmentFixture(t)
	profile.Source.WorkspaceClaim = "pro-snapshot"
	registration := trialHermesPlacement{
		historySourceBinding: historySourceBinding{UserID: 1, InstanceID: 7},
		Image:                profile.Source.Image, ScriptConfigMap: runtime + "-pro-v1", RunAsUser: 1000, ProSourceClaim: "original-pro-claim",
	}
	if runtime == "hermes" {
		profile.Source.HermesHistory = &registration
	} else {
		profile.Source.NativeHistory = &trialNativePlacement{Runtime: runtime, SourceProjectRoot: "/config/workspace/source",
			TargetProjectRoot: "/config/workspace/target", trialHermesPlacement: registration}
	}
	profile.Source.WorkspaceFiles = &workspaceSource{UserID: 1, InstanceID: 7, Runtime: runtime, RelativeRoot: "home/workspace"}
	profile.Target.Namespace = "cm-drill-target-user-1"
	profile.Target.WorkspaceStorageClass = profile.Target.InstanceStorageClass
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	binding := registration.historySourceBinding
	pro := nativeHistorySourceBinding{Runtime: runtime, historySourceBinding: binding}
	workspaceRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspaceRoot, pro.workspaceHome()), 0700); err != nil {
		t.Fatal(err)
	}
	settings := map[string]string{
		"RESTORE_NAMESPACE":           profile.Target.Namespace,
		"WORKSPACE_FILES_TARGET_ROOT": workspaceRoot,
	}
	configured := New(func(name string) string {
		if value, found := settings[strings.TrimPrefix(name, "SYSTEM_BACKUP_TRIAL_")]; found {
			return value
		}
		return service.env(name)
	})
	if _, err := configured.environmentProfile(); err != nil {
		t.Fatal(err)
	}
	var archive manifest
	if runtime == "hermes" {
		archive.Hermes = &historyManifest{UserID: binding.UserID, InstanceID: binding.InstanceID}
	} else {
		archive.Workspace = &workspaceManifest{Runtime: runtime, workspaceSelection: workspaceSelection{
			UserID: binding.UserID, InstanceID: binding.InstanceID, RelativeDir: "home/workspace",
		}}
	}
	if _, err := configured.proRestorePVC(archive); !errors.Is(err, domain.ErrIsolation) {
		t.Fatalf("Lite archive routed into a Pro profile: %v", err)
	}
	if runtime == "hermes" {
		archive.HermesPro = &binding
	} else {
		archive.NativePro = &pro
	}
	if _, err := configured.proRestorePVC(archive); !errors.Is(err, errWorkspaceFiles) {
		t.Fatalf("ordinary directory accepted in place of target PVC: %v", err)
	}
	mounted := os.Getenv("CLAWMANAGER_PRO_TRIAL_TARGET_MOUNT")
	if mounted != "" {
		settings["WORKSPACE_FILES_TARGET_ROOT"] = mounted
		pvc, err := configured.proRestorePVC(archive)
		if err != nil || pvc == nil || *pvc != pro.instancePVC(profile.Target.WorkspaceClaim) {
			t.Fatalf("registered claim not selected from mounted target: %+v, %v", pvc, err)
		}
	}
	unrelated := pro
	unrelated.InstanceID++
	if runtime == "hermes" {
		archive.HermesPro = &unrelated.historySourceBinding
	} else {
		archive.NativePro = &unrelated
	}
	if _, err := configured.proRestorePVC(archive); !errors.Is(err, domain.ErrIsolation) {
		t.Fatalf("unrelated Pro instance accepted by profile: %v", err)
	}
	if source := os.Getenv("CLAWMANAGER_WORKSPACE_TRIAL_SOURCE_MOUNT"); source != "" && mounted != "" {
		profile.Side = "source"
		data, err := json.Marshal(profile)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		settings["WORKSPACE_FILES_SELECTION_ROOT"] = source
		checkProWorkspaceRoundTrip(t, configured, pro)
	}
}

func checkProWorkspaceRoundTrip(t *testing.T, service *Service, binding nativeHistorySourceBinding) {
	t.Helper()
	ctx := context.Background()
	selection := workspaceSelection{UserID: binding.UserID, InstanceID: binding.InstanceID, RelativeDir: "home/workspace/sub/nested/selection"}
	archive, files, err := service.captureRegisteredWorkspace(ctx, proHistorySQLFixture(binding.Runtime), selection, &binding)
	if err != nil || files == nil || files.workspaceSelection != selection {
		t.Fatalf("Pro workspace capture: %+v, %v", files, err)
	}
	root, err := service.openWorkspaceTarget()
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := checkWorkspaceDestination(ctx, root, *files, archive); err != nil {
		t.Fatal(err)
	}
	if err := restoreWorkspaceFiles(ctx, root, *files, archive); err != nil {
		t.Fatal(err)
	}
	if err := verifyWorkspaceFiles(ctx, root, *files, archive); err != nil {
		t.Fatal(err)
	}
	content, err := root.ReadFile(files.location() + "/uploads/input.txt")
	if err != nil || string(content) != "selected workspace bytes" {
		t.Fatalf("Pro workspace file differs: %v", err)
	}
	if _, err := root.Stat(binding.workspaceHome() + "/workspace/sub/nested/sibling.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an unselected file reached the Pro volume")
	}
}

func TestTrialEnvironmentBindsOpenCodeProjectRoots(t *testing.T) {
	service, profile, file := trialEnvironmentFixture(t)
	profile.Source.WorkspaceClaim = "source-workspace"
	profile.Source.NativeHistory = &trialNativePlacement{
		Runtime: "opencode", SourceProjectRoot: "/source/projects", TargetProjectRoot: "/target/projects",
		trialHermesPlacement: trialHermesPlacement{
			historySourceBinding: historySourceBinding{UserID: 1, InstanceID: 7},
			Image:                profile.Source.Image, ScriptConfigMap: "opencode-history-v1", RunAsUser: 200007,
		},
	}
	write := func(value trialEnvironment) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(profile)
	registered, err := service.environmentProfile()
	if err != nil || registered.Source.NativeHistory == nil || *registered.Source.NativeHistory != *profile.Source.NativeHistory {
		t.Fatalf("OpenCode registration was not read back: %v", err)
	}
	for _, root := range []string{"", "/", "/target/../other", "/target/p\tq", "/" + strings.Repeat("a", 480)} {
		profile.Source.NativeHistory.TargetProjectRoot = root
		write(profile)
		if _, err := service.environmentProfile(); err == nil {
			t.Fatalf("invalid OpenCode target project was accepted: %q", root)
		}
	}
	profile.Source.NativeHistory.TargetProjectRoot = "/target/projects"
	profile.Target.WorkspaceClaim = profile.Target.ArtifactClaim
	write(profile)
	if _, err := service.environmentProfile(); err == nil {
		t.Fatal("OpenCode restore was allowed to reuse the artifact claim")
	}
}

func TestTrialAdminStartsOnlyTheRegisteredJob(t *testing.T) {
	service, profile, _ := trialEnvironmentFixture(t)
	var mu sync.Mutex
	patches := 0
	suspended := true
	job := batch.Job{
		TypeMeta: meta.TypeMeta{APIVersion: "batch/v1", Kind: "Job"},
		ObjectMeta: meta.ObjectMeta{
			Name: profile.Job.Name, Namespace: profile.Target.Namespace, UID: profile.Job.UID, ResourceVersion: "100",
			Annotations: map[string]string{trialEnvironmentRevision: profile.Revision},
		},
		Spec: batch.JobSpec{Suspend: &suspended},
	}
	kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		wantPath := "/apis/batch/v1/namespaces/" + job.Namespace + "/jobs/" + job.Name
		if req.URL.Path != wantPath {
			t.Errorf("unexpected Kubernetes resource %q", req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Method == http.MethodPatch {
			patches++
			raw, err := io.ReadAll(req.Body)
			want := fmt.Sprintf(`[{"op":"test","path":"/metadata/uid","value":"%s"},{"op":"test","path":"/metadata/resourceVersion","value":"%s"},{"op":"test","path":"/spec/suspend","value":true},{"op":"replace","path":"/spec/suspend","value":false}]`, job.UID, job.ResourceVersion)
			if err != nil || req.Header.Get("Content-Type") != "application/json-patch+json" || string(raw) != want {
				t.Errorf("unexpected Job patch %s: %v", raw, err)
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			suspended = false
			job.ResourceVersion = "101"
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if req.Method != http.MethodGet {
			t.Errorf("unexpected Kubernetes method %s", req.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		_ = json.NewEncoder(w).Encode(job)
	}))
	defer kube.Close()
	client, err := batchclient.NewForConfig(&rest.Config{Host: kube.URL})
	if err != nil {
		t.Fatal(err)
	}
	service.environmentJobs = func(namespace string) (environmentJobs, error) { return client.Jobs(namespace), nil }
	const secret = "trial-environment-fixture-jwt"
	t.Setenv("JWT_SECRET", secret)
	router := gin.New()
	service.Register(router.Group("/api/v1"), trialTestUsers{})
	request := func(method, path string, user int, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/admin/system-backup/trial"+path, strings.NewReader(body))
		if user != 0 {
			token, err := utils.GenerateToken(utils.TokenClaims{UserID: user, TokenType: "access"}, secret, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	for user, want := range map[int]int{0: http.StatusUnauthorized, 2: http.StatusForbidden, 3: http.StatusForbidden} {
		if rec := request(http.MethodPost, "/environment/prepare", user, ""); rec.Code != want {
			t.Fatalf("user %d got %d, want %d", user, rec.Code, want)
		}
	}
	if rec := request(http.MethodPost, "/environment/prepare", 1, `{"name":"another-job"}`); rec.Code != http.StatusBadRequest {
		t.Fatal("request was allowed to specify a preparation job")
	}
	ready := request(http.MethodGet, "/readiness", 1, "")
	if ready.Code != http.StatusOK || ready.Header().Get("Cache-Control") != "no-store" || !strings.Contains(ready.Body.String(), `"state":"waiting"`) {
		t.Fatalf("unexpected environment readiness: %d %s", ready.Code, ready.Body.String())
	}
	if rec := request(http.MethodPost, "/backups/"+strings.Repeat("a", 32)+"/restore", 1, ""); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "trial_environment_preparation") {
		t.Fatal("restore was not gated while the registered job was waiting")
	}
	for range 2 {
		if rec := request(http.MethodPost, "/environment/prepare", 1, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"running"`) {
			t.Fatalf("could not observe the already-started job: %d %s", rec.Code, rec.Body.String())
		}
	}
	mu.Lock()
	job.Status.Conditions = []batch.JobCondition{{Type: batch.JobComplete, Status: "True"}}
	mu.Unlock()
	if done := service.environment(context.Background(), false); done.State != "prepared" || done.missing("target") != "" || done.missing("source") == "" {
		t.Fatalf("unexpected completed target: %+v", done)
	}
	mu.Lock()
	job.UID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	job.Status.Conditions = nil
	suspended = true
	mu.Unlock()
	if rec := request(http.MethodPost, "/environment/prepare", 1, ""); !strings.Contains(rec.Body.String(), `"state":"unavailable"`) {
		t.Fatal("a job recreated under the same name was accepted")
	}
	mu.Lock()
	defer mu.Unlock()
	if patches != 1 || !suspended {
		t.Fatal("duplicate request or replacement modified a Job")
	}
}
