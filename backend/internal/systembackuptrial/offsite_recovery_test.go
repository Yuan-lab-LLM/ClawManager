package systembackuptrial

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestRecoveryVersionSelection(t *testing.T) {
	p := trialEnvironment{Side: "target", Source: trialPlacement{Cluster: "a", Namespace: "source-ns", ArtifactClaim: "source-archive"}, Target: trialPlacement{Cluster: "b", Namespace: "cm-drill-target", ArtifactClaim: "target-archive"}}
	id := strings.Repeat("1", 32)
	data, receipt, _ := deliveryFixture(t, p, id, "from object store")
	prefix := recoveryPrefix(p)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" {
			t.Errorf("unexpected %s", r.Method)
		}
		if q.Has("versions") {
			if q.Get("prefix") != prefix {
				t.Error("wrong scope")
			}
			io.WriteString(w, "<ListVersionsResult>")
			for i := 1; i <= 12; i++ {
				fmt.Fprintf(w, "<Version><Key>%s%s.tar</Key><VersionId>v%d</VersionId><Size>%d</Size><LastModified>2026-11-%02dT12:00:00.000Z</LastModified></Version>", prefix, id, i, len(data), i)
			}
			for _, key := range []string{prefix + "test.txt", prefix + "../" + id + ".tar", "elsewhere/" + id + ".tar"} {
				fmt.Fprintf(w, "<Version><Key>%s</Key><VersionId>v99</VersionId><Size>3</Size><LastModified>2026-12-10T12:00:00.000Z</LastModified></Version>", key)
			}
			io.WriteString(w, "</ListVersionsResult>")
			return
		}
		if q.Get("versionId") == "" {
			t.Error("unpinned get")
		}
		w.Header().Set("x-amz-version-id", "v12")
		w.Header().Set("Last-Modified", "Tue, 10 Nov 2026 12:00:00 GMT")
		w.Header().Set("ETag", "\"test\"")
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.Write(data)
	}))
	defer server.Close()
	store, err := (offsiteConfig{Endpoint: strings.TrimPrefix(server.URL, "https://"), Bucket: "cm-test", Region: "us-east-1", AccessKey: "test-key", SecretKey: "test-secret"}).store(server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	rows, next, err := store.recoveryPage(ctx, p, "123", "")
	if err != nil || len(rows) != 10 || len(next) != 116 || rows[0].Version != "v12" || rows[0].Revision != "123" {
		t.Fatalf("first page: %v %v", len(rows), err)
	}
	tail, end, err := store.recoveryPage(ctx, p, "123", next)
	if err != nil || len(tail) != 2 || end != "" || tail[0].Version != "v2" {
		t.Fatal(tail, end, err)
	}
	if e := store.probeRecovery(ctx, p); e != "" {
		t.Fatal(e)
	}
	pick := rows[0].recoveryPick
	for _, v := range []recoveryPick{rows[1].recoveryPick, {strings.Repeat("2", 32), pick.Version, pick.Size, "123"}, {id, pick.Version, pick.Size + 1, "123"}, {id, "null", pick.Size, "123"}} {
		if body, err := store.openRecovery(ctx, p, v); err == nil {
			body.Close()
			t.Fatal("wrong object accepted")
		}
	}
	body, err := store.openRecovery(ctx, p, pick)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	h, err := receiveDelivery(ctx, root, p, body)
	if err != nil || h.BackupID != id || h.CiphertextSHA256 != receipt.SHA256 {
		t.Fatal(h, err)
	}
}
