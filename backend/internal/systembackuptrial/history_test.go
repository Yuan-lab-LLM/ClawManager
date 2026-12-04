package systembackuptrial

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	staging "clawreef/internal/systembackuptrial/envelope"
	domain "clawreef/internal/systembackuptrial/records"
)

const historyFixture = `{"format":"clawmanager-trial-hermes-history.v1","user_id":1,"instance_id":7,"transcript_sha256":"ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01","sessions":[{"id":"session","messages":[{"role":"user","content":"fixture prompt"},{"role":"assistant","content":"fixture reply"}]}]}`

const nativeHistoryFixture = `{"format":"clawmanager-trial-opencode-history.v1","user_id":1,"instance_id":7,
"source_root":"/project","transcript_sha256":"ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01",
"sessions":[{"info":{"id":"ses_parent","location":{"directory":"/project"}},"messages":[]},
{"info":{"id":"ses_child","parentID":"ses_parent","location":{"directory":"/project/p"}},
"messages":[{"id":"msg_question","type":"user","text":"fixture prompt"}]}]}`

const legacyOpenCodeHistoryFixture = `{"format":"clawmanager-trial-opencode-history.v1","storage":"legacy-sqlite-v1","user_id":1,"instance_id":7,
"source_root":"/project","transcript_sha256":"ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01",
"sessions":[{"info":{"id":"ses_parent","location":{"directory":"/project"},"legacy_project":{"id":"0123456789abcdef0123456789abcdef01234567","directory":"/project"}},"messages":[]},
{"info":{"id":"ses_child","parentID":"ses_parent","location":{"directory":"/project/p"},"legacy_project":{"id":"0123456789abcdef0123456789abcdef01234567","directory":"/project"}},
"messages":[{"id":"msg_question","type":"user","info":{"id":"msg_question","sessionID":"ses_child","role":"user"},
"parts":[{"id":"prt_question","sessionID":"ses_child","messageID":"msg_question","type":"text","text":"fixture prompt"}]}]}]}`

const openClawHistoryFixture = `{"format":"clawmanager-trial-openclaw-history.v1","user_id":1,"instance_id":7,
"source_root":"/project","transcript_sha256":"ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01",
"sessions":[{"id":"main:session-one","agent":"main","session":"session-one","keys":["agent:main:main"],
"events":[{"type":"session","id":"session-one"},{"type":"message","id":"question","message":{"role":"user"}}]}]}`

const deepSeekHistoryFixture = `{"format":"clawmanager-trial-deepseek-harness-history.v1","user_id":1,"instance_id":7,
"source_root":"/project","transcript_sha256":"ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01ab01",
"sessions":[{"header":{"id":"child","parentSession":"parent","origin":"subagent","version":4,"cwd":"/project/p","isSeeded":false,"createdAt":42},
"inheritedEventCount":0,"events":[{"seq":0,"type":"user/message","text":"fixture prompt"}]},
{"header":{"id":"parent","version":4,"cwd":"/project","isSeeded":false,"createdAt":41},"inheritedEventCount":0,"events":[]}],
"attachments":[{"data":"YWJj","sha256":"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}]}`

func TestTrialTransfersSealedContentAndLegacyArtifacts(t *testing.T) {
	ctx := context.Background()
	master := bytes.Repeat([]byte{0x21}, 32)
	for _, variant := range []string{"legacy", "hermes", "workspace", "combined", "native_combined", "openclaw_combined", "deepseek_combined",
		"hermes_pro", "opencode_pro", "opencode_legacy_pro", "openclaw_pro", "deepseek_pro", "misbound_pro_owner", "misbound_pro_mode",
		"misbound_pro_location", "misbound_native_pro_mode", "misbound_native_pro_runtime", "misbound_native_pro_root",
		"misbound_native", "misbound_history", "misbound_workspace"} {
		t.Run(variant, func(t *testing.T) {
			native := strings.Contains(variant, "native") || strings.HasPrefix(variant, "opencode_") ||
				strings.HasPrefix(variant, "openclaw_") || strings.HasPrefix(variant, "deepseek_")
			runtime, nativeFixture, sessionCount := "opencode", nativeHistoryFixture, 2
			if variant == "opencode_legacy_pro" {
				nativeFixture = legacyOpenCodeHistoryFixture
			}
			if strings.HasPrefix(variant, "openclaw_") {
				runtime, nativeFixture, sessionCount = "openclaw", openClawHistoryFixture, 1
			}
			if strings.HasPrefix(variant, "deepseek_") {
				runtime, nativeFixture, sessionCount = "deepseek-harness", deepSeekHistoryFixture, 2
			}
			snapshot := historySQLFixture()
			if native {
				snapshot = nativeHistorySQLFixture(runtime)
			}
			pro := strings.Contains(variant, "_pro")
			if pro && !strings.HasSuffix(variant, "_mode") {
				proRuntime := "hermes"
				if native {
					proRuntime = runtime
				}
				snapshot = proHistorySQLFixture(proRuntime)
			}
			digest, err := domain.Digest(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			source, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			target, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			m := manifest{SourceUUID: "source-mysql", SHA256: digest, Counts: counts(snapshot)}
			if pro && native {
				m.NativePro = &nativeHistorySourceBinding{Runtime: runtime, historySourceBinding: historySourceBinding{UserID: 1, InstanceID: 7}}
			} else if pro {
				m.HermesPro = &historySourceBinding{UserID: 1, InstanceID: 7}
			}
			var payload, files []byte
			if m.HermesPro != nil || variant == "hermes" || variant == "combined" || variant == "misbound_history" {
				payload = []byte(historyFixture)
				binding := m.HermesPro
				if variant == "misbound_pro_mode" {
					binding = nil
				}
				description, err := describeHistory(payload, snapshot, binding)
				if err != nil || description.Sessions != 1 || description.Messages != 2 {
					t.Fatalf("invalid history description: %+v %v", description, err)
				}
				if variant == "misbound_history" {
					description.UserID++
				}
				m.Hermes = &description
			}
			if native {
				if pro && variant != "misbound_native_pro_root" {
					nativeFixture = strings.ReplaceAll(nativeFixture, "/project", "/config/workspace")
				}
				payload = []byte(nativeFixture)
				binding := m.NativePro
				if variant == "misbound_native_pro_mode" {
					binding = nil
				}
				description, err := describeNativeHistory(payload, runtime, snapshot, nil, binding)
				if err != nil || description.Sessions != sessionCount || description.Messages != 1 {
					t.Fatalf("invalid native history description: %+v %v", description, err)
				}
				if variant == "misbound_native" {
					description.UserID++
				}
				if variant == "misbound_native_pro_runtime" {
					m.NativePro.Runtime = "openclaw"
				}
				m.NativeHistory = &description
			}
			if pro || variant == "workspace" || variant == "combined" || variant == "native_combined" || variant == "openclaw_combined" || variant == "deepseek_combined" || variant == "misbound_workspace" {
				var description workspaceManifest
				files, description = workspaceFixture(t)
				if variant == "misbound_workspace" {
					description.InstanceID++
				}
				if native {
					description.Runtime = runtime
				}
				if pro && variant != "misbound_pro_location" {
					description.RelativeDir = "home/workspace"
				}
				m.Workspace = &description
			}
			if variant == "misbound_pro_owner" {
				m.HermesPro.UserID++
			}
			id := newID()
			b := binding(id)
			receipt, err := staging.SealFile(ctx, source, b.Path, taskKey(master, id), b, func(w io.Writer) error {
				if err := json.NewEncoder(w).Encode(m); err != nil {
					return err
				}
				if _, err := w.Write(payload); err != nil {
					return err
				}
				if _, err := w.Write(files); err != nil {
					return err
				}
				return domain.Encode(w, snapshot)
			})
			if err != nil {
				t.Fatal(err)
			}
			ciphertext, err := source.ReadFile(receipt.Name)
			if err != nil || bytes.Contains(ciphertext, []byte("fixture prompt")) || bytes.Contains(ciphertext, []byte("fixture input")) {
				t.Fatal("source ciphertext unavailable or contains plaintext")
			}
			if err := target.WriteFile(receipt.Name, ciphertext, 0400); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(artifact{Receipt: receipt})
			if err != nil {
				t.Fatal(err)
			}
			if err := target.WriteFile(id+".receipt", raw, 0400); err != nil {
				t.Fatal(err)
			}
			keyFile := filepath.Join(t.TempDir(), "trial-key")
			if err := os.WriteFile(keyFile, []byte(strings.Repeat("21", 32)), 0600); err != nil {
				t.Fatal(err)
			}
			settings := map[string]string{
				"RESTORE_ISOLATED": "true", "RESTORE_UUID": "isolated-target", "KEY_FILE": keyFile, "READ_DIR": target.Name(),
			}
			service := New(func(name string) string { return settings[strings.TrimPrefix(name, "SYSTEM_BACKUP_TRIAL_")] })
			preview := service.checkRestoreArtifact(ctx, id)
			wantMissing := map[string]string{
				"hermes": "hermes_history", "combined": "hermes_history", "workspace": "workspace_files",
				"native_combined": "native_history", "openclaw_combined": "native_history", "deepseek_combined": "native_history", "misbound_native": "restore_artifact_readback",
				"misbound_history": "restore_artifact_readback", "misbound_workspace": "restore_artifact_readback",
				"misbound_pro_owner":       "restore_artifact_readback",
				"misbound_native_pro_mode": "restore_artifact_readback", "misbound_native_pro_runtime": "restore_artifact_readback",
				"misbound_native_pro_root": "restore_artifact_readback",
				"misbound_pro_mode":        "restore_artifact_readback", "misbound_pro_location": "restore_artifact_readback",
			}[variant]
			wantReadback := !strings.HasPrefix(variant, "misbound_")
			if pro && wantReadback {
				wantMissing = "isolation"
			}
			if preview.BackupID != id || preview.Missing != wantMissing || preview.Readback != wantReadback {
				t.Fatalf("unexpected artifact preflight: %+v", preview)
			}
			if native && wantReadback && (preview.NativeHistory == nil || preview.NativeHistory.Runtime != runtime || preview.Files == nil) {
				t.Fatalf("combined native receipt is incomplete: %+v", preview)
			}
			if (wantReadback && preview.CiphertextSHA256 != receipt.SHA256) || (!wantReadback && preview.CiphertextSHA256 != "") {
				t.Fatalf("preflight advertised the wrong ciphertext digest: %+v", preview)
			}
			if variant == "legacy" {
				dsnFile := filepath.Join(t.TempDir(), "target-dsn")
				if err := os.WriteFile(dsnFile, []byte("fixture:fixture@tcp(127.0.0.1:1)/cm_drill_trial_fixture"), 0600); err != nil {
					t.Fatal(err)
				}
				settings["RESTORE_DSN_FILE"], settings["RESTORE_READ_DSN_FILE"] = dsnFile, dsnFile
				settings["RESTORE_NAMESPACE"], settings["RESTORE_STORAGE_CLASS"] = "cm-drill-fixture", "fixture"
				wrong := Task{BackupID: id, expectedCiphertextSHA256: strings.Repeat("0", 64)}
				if err := service.restore(ctx, &wrong); !errors.Is(err, errArtifactChanged) || wrong.Stage != "readback" || wrong.Readback {
					t.Fatalf("restore accepted a ciphertext that differed from preflight: %v (%+v)", err, wrong)
				}
				settings["RESTORE_UUID"] = m.SourceUUID
				if same := service.checkRestoreArtifact(ctx, id); same.Missing != "restore_isolation" || same.Readback {
					t.Fatalf("source database admitted as target: %+v", same)
				}
				settings["RESTORE_UUID"] = "isolated-target"
				if missing := service.checkRestoreArtifact(ctx, newID()); missing.Missing != "restore_artifact_missing" {
					t.Fatalf("missing artifact not reported: %+v", missing)
				}
			}
			store := storage{reader: target}
			imported, err := store.metadata(id)
			if err != nil {
				t.Fatal(err)
			}
			bundle, err := store.snapshot(ctx, id, imported, master)
			if !wantReadback {
				if !errors.Is(err, errReadback) {
					t.Fatalf("misbound history accepted: %v", err)
				}
				return
			}
			if err != nil || bundle.manifest.SHA256 != digest || !bytes.Equal(bundle.history, payload) || !bytes.Equal(bundle.workspace, files) {
				t.Fatalf("target readback did not match the original artifact: %v", err)
			}
		})
	}
}

func openCodeHistorySQLFixture() domain.Snapshot {
	return nativeHistorySQLFixture("opencode")
}

func nativeHistorySQLFixture(runtime string) domain.Snapshot {
	snapshot := historySQLFixture()
	for _, table := range snapshot.Tables {
		if table.Name == "instances" {
			table.Rows[0]["type"] = domain.Text(runtime)
		}
	}
	return snapshot
}

func TestOpenClawHistoryCaptureChecksOwnerAndSelectedAgent(t *testing.T) {
	selection := &historySessionSelection{historySourceBinding: historySourceBinding{UserID: 1, InstanceID: 7}, SessionIDs: []string{"main:session-one"}}
	snapshot := nativeHistorySQLFixture("openclaw")
	manifest, err := describeNativeHistory([]byte(openClawHistoryFixture), "openclaw", snapshot, selection, nil)
	if err != nil || manifest.Runtime != "openclaw" || manifest.Sessions != 1 || manifest.Messages != 1 {
		t.Fatalf("valid OpenClaw capture could not be read: %v, %+v", err, manifest)
	}
	for name, raw := range map[string]string{
		"wrong agent":     strings.Replace(openClawHistoryFixture, `"agent":"main"`, `"agent":"other"`, 1),
		"wrong key":       strings.Replace(openClawHistoryFixture, `"agent:main:main"`, `"agent:other:main"`, 1),
		"wrong header":    strings.Replace(openClawHistoryFixture, `"id":"session-one"`, `"id":"session-two"`, 1),
		"different owner": strings.Replace(openClawHistoryFixture, `"user_id":1`, `"user_id":2`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := describeNativeHistory([]byte(raw), "openclaw", snapshot, selection, nil); !errors.Is(err, errNativeHistory) {
				t.Fatalf("invalid OpenClaw capture accepted: %v", err)
			}
		})
	}
	selection.SessionIDs[0] = "other:session-one"
	if _, err := describeNativeHistory([]byte(openClawHistoryFixture), "openclaw", snapshot, selection, nil); !errors.Is(err, errNativeHistory) {
		t.Fatal("OpenClaw capture accepted an unselected agent session")
	}
}

func TestNativeHistoryCaptureChecksLineageAndWorkspace(t *testing.T) {
	selection := &historySessionSelection{historySourceBinding: historySourceBinding{UserID: 1, InstanceID: 7}, SessionIDs: []string{"ses_child"}}
	snapshot := openCodeHistorySQLFixture()
	if _, err := describeNativeHistory([]byte(nativeHistoryFixture), "opencode", snapshot, selection, nil); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"missing parent":     strings.Replace(nativeHistoryFixture, `"parentID":"ses_parent"`, `"parentID":"ses_missing"`, 1),
		"unselected session": strings.Replace(nativeHistoryFixture, `"parentID":"ses_parent",`, "", 1),
		"foreign workspace":  strings.Replace(nativeHistoryFixture, `"/project/p"`, `"/project2/p"`, 1),
		"different instance": strings.Replace(nativeHistoryFixture, `"instance_id":7`, `"instance_id":8`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := describeNativeHistory([]byte(raw), "opencode", snapshot, selection, nil); !errors.Is(err, errNativeHistory) {
				t.Fatalf("invalid native capture accepted: %v", err)
			}
		})
	}
	if _, err := describeNativeHistory([]byte(nativeHistoryFixture), "opencode", historySQLFixture(), selection, nil); !errors.Is(err, errNativeHistory) {
		t.Fatal("native capture accepted a different runtime")
	}
	if _, err := describeNativeHistory([]byte(legacyOpenCodeHistoryFixture), "opencode", snapshot, selection, nil); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"unknown storage": strings.Replace(legacyOpenCodeHistoryFixture, `"legacy-sqlite-v1"`, `"unknown-layout"`, 1),
		"outside project": strings.Replace(legacyOpenCodeHistoryFixture, `"directory":"/project"}},"messages"`, `"directory":"/outside"}},"messages"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := describeNativeHistory([]byte(raw), "opencode", snapshot, selection, nil); !errors.Is(err, errNativeHistory) {
				t.Fatalf("invalid legacy native capture accepted: %v", err)
			}
		})
	}
}

func TestDeepSeekHistoryCaptureChecksRelatedSessionsAndAttachments(t *testing.T) {
	const runtime = "deepseek-harness"
	snapshot := nativeHistorySQLFixture(runtime)
	selection := &historySessionSelection{historySourceBinding: historySourceBinding{UserID: 1, InstanceID: 7}, SessionIDs: []string{"parent"}}
	result, err := describeNativeHistory([]byte(deepSeekHistoryFixture), runtime, snapshot, selection, nil)
	if err != nil || result.Sessions != 2 || result.Messages != 1 {
		t.Fatalf("valid DeepSeek Harness capture failed: %+v %v", result, err)
	}
	for name, raw := range map[string]string{
		"unselected child":   strings.Replace(deepSeekHistoryFixture, `"origin":"subagent",`, "", 1),
		"cyclic lineage":     strings.Replace(deepSeekHistoryFixture, `"parentSession":"parent"`, `"parentSession":"child"`, 1),
		"outside workspace":  strings.Replace(deepSeekHistoryFixture, `"cwd":"/project/p"`, `"cwd":"/other"`, 1),
		"missing event":      strings.Replace(deepSeekHistoryFixture, `"seq":0`, `"seq":1`, 1),
		"changed attachment": strings.Replace(deepSeekHistoryFixture, `"data":"YWJj"`, `"data":"YWJk"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := describeNativeHistory([]byte(raw), runtime, snapshot, selection, nil); !errors.Is(err, errNativeHistory) {
				t.Fatalf("invalid DeepSeek Harness capture accepted: %v", err)
			}
		})
	}
}

func TestNativeHistoryRequiresPublishedWorkspace(t *testing.T) {
	dir, err := os.MkdirTemp("", "nh-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "h.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("Unix socket unavailable: %v", err)
	}
	target := historyTarget{socket: socket, root: "/isolated", native: true}
	description, err := describeNativeHistory([]byte(nativeHistoryFixture), "opencode", openCodeHistorySQLFixture(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Trial-Workspace-Root") != target.root {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/healthz":
			_ = json.NewEncoder(w).Encode(map[string]bool{"ready": true})
		case "/preflight/1/7", "/restore/1/7", "/verify/1/7":
			_ = json.NewEncoder(w).Encode(description.historyReceipt)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := target.ready(ctx); !errors.Is(err, errNativeHistory) {
		t.Fatalf("staging-only adapter passed target readiness: %v", err)
	}
	if err := target.run(ctx, "preflight", description.historyManifest, []byte(nativeHistoryFixture)); err != nil {
		t.Fatalf("preflight should not publish: %v", err)
	}
	for _, mode := range []string{"restore", "verify"} {
		if err := target.run(ctx, mode, description.historyManifest, []byte(nativeHistoryFixture)); !errors.Is(err, errNativeHistory) {
			t.Fatalf("%s accepted a receipt from an unpublished workspace: %v", mode, err)
		}
	}
}

func TestTrialHermesHistoryRejectsWrongOwner(t *testing.T) {
	payload := strings.Replace(historyFixture, `"user_id":1`, `"user_id":42`, 1)
	if _, err := describeHistory([]byte(payload), historySQLFixture(), nil); !errors.Is(err, errHistory) {
		t.Fatalf("history from a different owner accepted: %v", err)
	}
}

func TestTrialHermesAdapterUsesPrivateSocketAndChecksReceipt(t *testing.T) {
	dir, err := os.MkdirTemp("", "h-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "hermes.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	history, err := describeHistory([]byte(historyFixture), historySQLFixture(), nil)
	if err != nil {
		t.Fatal(err)
	}
	target := historyTarget{socket: socket, root: "/test/hermes-workspaces"}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Trial-Workspace-Root") != target.root {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != historyFixture {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		result := history.historyReceipt
		switch r.URL.Path {
		case "/restore/1/7", "/preflight/1/7":
		case "/verify/1/7":
			result.Messages = 0
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(result)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := target.ready(ctx); err != nil {
		t.Fatal(err)
	}
	if err := target.run(ctx, "restore", history, []byte(historyFixture)); err != nil {
		t.Fatal(err)
	}
	if err := target.run(ctx, "preflight", history, []byte(historyFixture)); err != nil {
		t.Fatal(err)
	}
	if err := target.run(ctx, "verify", history, []byte(historyFixture)); !errors.Is(err, errHistory) {
		t.Fatalf("mismatched response accepted: %v", err)
	}
}

func historySQLFixture() domain.Snapshot {
	columns := map[string]string{
		"users":                        "id username email password_hash role is_active created_at updated_at auth_provider login_alias external_id",
		"user_quotas":                  "id user_id max_instances max_cpu_cores max_memory_gb max_storage_gb max_gpu_count created_at updated_at",
		"instances":                    "id user_id owner name alias description type runtime_type runtime_variant instance_mode cpu_cores memory_gb disk_gb gpu_enabled gpu_type gpu_count os_type os_version image_registry image_tag environment_overrides_json storage_class mount_path openclaw_config_snapshot_id created_at updated_at",
		"openclaw_injection_snapshots": "id instance_id user_id mode rendered_manifest_json rendered_env_json status created_at updated_at",
		"instance_config_revisions":    "id instance_id revision_no content_json checksum status published_by published_at activated_at created_at updated_at",
		"instance_desired_state":       "id instance_id desired_config_revision_id updated_by updated_at created_at",
	}
	data := map[string]map[string]string{
		"users":     {"id": "1", "username": "admin", "auth_provider": "local", "password_hash": "fixture", "role": "admin", "is_active": "1"},
		"instances": {"id": "7", "user_id": "1", "type": "hermes", "runtime_type": "gateway", "instance_mode": "lite"},
	}
	snapshot := domain.Snapshot{Version: domain.Version}
	for name, columnList := range columns {
		table := domain.Table{Name: name, Engine: "InnoDB", PrimaryKey: []string{"id"}}
		row := make(domain.Row)
		for _, column := range strings.Fields(columnList) {
			table.Columns = append(table.Columns, domain.Column{Name: column, Type: "varchar(255)", Nullable: true})
			if value, ok := data[name][column]; ok {
				row[column] = domain.Text(value)
			} else {
				row[column] = domain.Cell{Null: true}
			}
		}
		if data[name] != nil {
			table.Rows = []domain.Row{row}
		}
		snapshot.Tables = append(snapshot.Tables, table)
	}
	return snapshot
}

func proHistorySQLFixture(runtime string) domain.Snapshot {
	snapshot := nativeHistorySQLFixture(runtime)
	for _, table := range snapshot.Tables {
		if table.Name == "instances" {
			table.Rows[0]["instance_mode"] = domain.Text("pro")
			table.Rows[0]["runtime_type"] = domain.Text("desktop")
			table.Rows[0]["mount_path"] = domain.Text("/config")
		}
	}
	return snapshot
}
