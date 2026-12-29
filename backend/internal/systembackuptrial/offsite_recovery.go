package systembackuptrial

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/minio/minio-go/v7"
	"k8s.io/apimachinery/pkg/util/validation"
)

// The target has its own identity. Never use source credentials, the source
// API, or a caller-supplied object key when recovering a lost site.
func (s *Service) recoveryConfigured(p trialEnvironment) bool {
	if p.Side != "target" || p.Target.ServiceAccount == "default" || s.value("RUNTIME_BACKUP_ID") != "" ||
		!validOffsiteEndpoint(s.value("RECOVERY_ENDPOINT")) {
		return false
	}
	name := s.value("RECOVERY_SECRET")
	v := p.Target
	return len(validation.IsDNS1123Subdomain(name)) == 0 && name != v.KeySecret && name != v.RestoreReadSecret &&
		name != v.RestoreWriteSecret && name != v.RuntimeSecret && name != v.TeamRedisSecret
}

func recoveryPrefix(p trialEnvironment) string {
	p.Side = "source"
	return "clawmanager/" + profilePlacementID(p) + "/"
}

type recoveryPick struct {
	ID       string `json:"backup_id"`
	Version  string `json:"version"`
	Size     int64  `json:"size"`
	Revision string `json:"revision"`
}

func (v recoveryPick) valid() bool {
	return taskID.MatchString(v.ID) && v.Size > 0 && v.Version != "" && v.Version != "null" &&
		len(v.Version) <= 1024 && utf8.ValidString(v.Version) && !strings.ContainsAny(v.Version, "\x00\r\n")
}

type recoveryObject struct {
	recoveryPick
	Uploaded int64 `json:"uploaded_ms"`
}

func (o recoveryObject) cursor() string {
	return fmt.Sprintf("%020d%s%s", o.Uploaded, o.ID, sourceMaterialSHA256([]byte(o.Version)))
}

const recoveryPageSize = 10

// S3 orders by key (random backup ID), not upload time. Keep only the
// newest page below the cursor, including earlier versions of the same key.
func (store offsiteStore) recoveryPage(ctx context.Context, p trialEnvironment, revision, before string) ([]recoveryObject, string, error) {
	prefix := recoveryPrefix(p)
	rows := make([]recoveryObject, 0, recoveryPageSize+2)
	for info := range store.client.ListObjects(ctx, store.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true, WithVersions: true}) {
		if info.Err != nil {
			return nil, "", info.Err
		}
		if info.IsDeleteMarker || !strings.HasPrefix(info.Key, prefix) || !strings.HasSuffix(info.Key, ".tar") || info.LastModified.IsZero() {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(info.Key, prefix), ".tar")
		row := recoveryObject{recoveryPick{id, info.VersionID, info.Size, revision}, info.LastModified.UnixMilli()}
		if !row.valid() || row.Size > p.deliveryLimit() {
			continue
		}
		key := row.cursor()
		if before != "" && key >= before {
			continue
		}
		at := sort.Search(len(rows), func(i int) bool { return rows[i].cursor() <= key })
		if at > recoveryPageSize || at < len(rows) && rows[at].cursor() == key {
			continue
		}
		rows = append(rows, recoveryObject{})
		copy(rows[at+1:], rows[at:])
		rows[at] = row
		if len(rows) > recoveryPageSize+1 {
			rows = rows[:recoveryPageSize+1]
		}
	}
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if len(rows) > recoveryPageSize {
		return rows[:recoveryPageSize], rows[recoveryPageSize-1].cursor(), nil
	}
	return rows, "", nil
}

func (store offsiteStore) probeRecovery(ctx context.Context, p trialEnvironment) string {
	rows, _, err := store.recoveryPage(ctx, p, "", "")
	if err != nil {
		return "listing"
	}
	if len(rows) == 0 {
		return ""
	}
	v := rows[0]
	options := minio.GetObjectOptions{VersionID: v.Version}
	if err := options.SetRange(0, 1); err != nil {
		return "version_unavailable"
	}
	body, meta, _, err := (minio.Core{Client: store.client}).GetObject(ctx, store.bucket, recoveryPrefix(p)+v.ID+".tar", options)
	if err != nil {
		return "version_unavailable"
	}
	defer body.Close()
	var first [1]byte
	if _, err := io.ReadFull(body, first[:]); err != nil || meta.VersionID != v.Version {
		return "version_unavailable"
	}
	return ""
}

func (s *Service) listRecoveryObjects(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, err := s.environmentProfile()
	if err != nil || !s.recoveryConfigured(p) {
		c.AbortWithStatus(404)
		return
	}
	before := c.Query("before")
	if before != "" && (len(before) != 116 || strings.Trim(before, "0123456789abcdef") != "") {
		c.AbortWithStatus(400)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	st, err := s.loadOffsite(ctx, p)
	if err != nil || st.secret == nil {
		c.JSON(503, gin.H{"code": "configuration"})
		return
	}
	store, err := st.config.store(nil)
	if err != nil {
		c.JSON(503, gin.H{"code": "configuration"})
		return
	}
	rows, next, err := store.recoveryPage(ctx, p, st.secret.ResourceVersion, before)
	if err != nil {
		c.JSON(502, gin.H{"code": "listing"})
		return
	}
	c.JSON(200, gin.H{"items": rows, "next": next})
}

func (s *Service) importRecoveryObject(c *gin.Context) {
	var v recoveryPick
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 8192))
	if err != nil || c.Request.URL.RawQuery != "" || c.ContentType() != "application/json" || !decodeDeliveryJSON(raw, &v) || !v.valid() || v.Revision == "" {
		c.AbortWithStatus(400)
		return
	}
	if e := requestAudit(c); e != nil {
		e.Object = v.ID
	}
	s.importDelivery(c, &v)
}

type recoveryStream struct {
	io.Reader
	io.Closer
}

func (store offsiteStore) openRecovery(ctx context.Context, p trialEnvironment, v recoveryPick) (io.ReadCloser, error) {
	if p.Side != "target" || !v.valid() || v.Size > p.deliveryLimit() {
		return nil, errTransfer
	}
	body, meta, _, err := (minio.Core{Client: store.client}).GetObject(ctx, store.bucket, recoveryPrefix(p)+v.ID+".tar", minio.GetObjectOptions{VersionID: v.Version})
	if err != nil {
		return nil, err
	}
	if meta.VersionID != v.Version || meta.Size != v.Size {
		body.Close()
		return nil, errReadback
	}
	// Match the selected ID and both placements before publishing any file.
	// Replay just the bounded header, streaming the remainder to the normal receiver.
	var head bytes.Buffer
	h, err := readDeliveryHandoff(tar.NewReader(io.TeeReader(io.LimitReader(body, 18<<10), &head)), p)
	if err != nil || h.BackupID != v.ID {
		body.Close()
		return nil, errTransfer
	}
	return recoveryStream{io.MultiReader(&head, body), body}, nil
}
