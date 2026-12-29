package systembackuptrial

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"runtime"

	staging "clawreef/internal/systembackuptrial/envelope"

	"github.com/gin-gonic/gin"
)

const (
	transferMediaType   = "application/x-tar"
	deferredHandoffKind = "clawmanager.trial-restore-handoff.deferred.v1"
	handoffKind         = "clawmanager.trial-restore-handoff.v1"
	maxTrialCiphertext  = maxTrialPlaintext + 1<<20
	maxTransferSize     = maxTrialCiphertext + 32<<10
	maxLiteTransfer     = maxLiteCiphertext + maxLiteMetadata + 2<<20
)

var errTransfer = errors.New("trial artifact package is invalid")
var errTransferConflict = errors.New("trial artifact already exists with different bytes")

type transferPlacement struct {
	Cluster       string `json:"cluster"`
	Namespace     string `json:"namespace"`
	ArtifactClaim string `json:"artifact_claim"`
}

func deliveryPlacement(p trialPlacement) transferPlacement {
	return transferPlacement{Cluster: p.Cluster, Namespace: p.Namespace, ArtifactClaim: p.ArtifactClaim}
}

type deliveryHandoff struct {
	Kind             string            `json:"kind"`
	BackupID         string            `json:"backup_id"`
	CiphertextSHA256 string            `json:"ciphertext_sha256"`
	Source           transferPlacement `json:"source"`
	Target           transferPlacement `json:"target"`
}

func newDeliveryHandoff(p trialEnvironment, id, digest string) deliveryHandoff {
	h := deliveryHandoff{Kind: handoffKind, BackupID: id, CiphertextSHA256: digest, Source: deliveryPlacement(p.Source)}
	if p.DeferredTarget {
		h.Kind = deferredHandoffKind
	} else {
		h.Target = deliveryPlacement(p.Target)
	}
	return h
}

func (h deliveryHandoff) valid(p trialEnvironment) bool {
	return taskID.MatchString(h.BackupID) && ciphertextDigest.MatchString(h.CiphertextSHA256) &&
		h == newDeliveryHandoff(p, h.BackupID, h.CiphertextSHA256)
}

func (h deliveryHandoff) matchesReceipt(r staging.Receipt) bool {
	return r.Name == binding(h.BackupID).Path && r.SHA256 == h.CiphertextSHA256 && r.Size > 0 && r.Size <= maxTrialCiphertext
}

func (h deliveryHandoff) matchesArtifact(a artifact, profile trialEnvironment) bool {
	if a.Lite == nil {
		return h.matchesReceipt(a.Receipt)
	}
	return profile.Source.LiteSiteSnapshotUID != "" && validLiteReceipt(h.BackupID, *a.Lite) &&
		a.Receipt.Name == binding(h.BackupID).Path && a.Receipt.SHA256 == h.CiphertextSHA256 &&
		a.Receipt.Size > 0 && a.Receipt.Size <= maxLiteMetadata+1<<20
}

func (p trialEnvironment) deliveryLimit() int64 {
	if p.Source.LiteSiteSnapshotUID != "" {
		return maxLiteTransfer
	}
	return maxTransferSize
}

// ExportDeferred reconstructs a delivery from a preserved source volume.
// No source database, Kubernetes API, or decryption key is needed.
func (s *Service) ExportDeferred(ctx context.Context, id string, dst io.Writer) error {
	p, err := s.environmentProfile()
	if err != nil || !p.sourceOnly() || !taskID.MatchString(id) {
		return errConfig
	}
	return s.streamDelivery(ctx, p, id, nil, func(_ int64, write func(io.Writer) error) error { return write(dst) })
}

// Keep offline exports and remotely stored packages byte-for-byte compatible.
func (s *Service) streamDelivery(ctx context.Context, p trialEnvironment, id string, expected *historyEntry, send func(int64, func(io.Writer) error) error) error {
	root, err := s.readerRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	meta, raw, err := (storage{reader: root}).metadataBytes(id)
	if err != nil || !decodeDeliveryJSON(raw, &meta) {
		return errTransfer
	}
	h := newDeliveryHandoff(p, id, meta.Receipt.SHA256)
	if !h.valid(p) || !h.matchesArtifact(meta, p) {
		return errTransfer
	}
	header, err := json.Marshal(h)
	if err != nil {
		return err
	}
	size := tarEntrySize(int64(len(header))) + tarEntrySize(int64(len(raw))) + tarEntrySize(meta.Receipt.Size) + 1024
	payload := meta.Receipt.Size
	lite := ""
	if meta.Lite != nil {
		lite = meta.Lite.SHA256
		size += tarEntrySize(meta.Lite.Size)
		payload += meta.Lite.Size
	}
	if expected != nil && (expected.Digest != h.CiphertextSHA256 || expected.LiteDigest != lite || expected.Bytes != payload) {
		return errReadback
	}
	ciphertext, err := staging.OpenFile(ctx, root, meta.Receipt)
	if err != nil {
		return err
	}
	defer ciphertext.Close()
	var parts []deliveryPart
	if meta.Lite != nil {
		file, err := openLitePart(root, *meta.Lite)
		if err != nil {
			return err
		}
		defer file.Close()
		parts = append(parts, deliveryPart{*meta.Lite, file})
	}
	return send(size, func(dst io.Writer) error { return writeDelivery(dst, h, meta.Receipt, raw, ciphertext, parts...) })
}

func (s *Service) handleExport(c *gin.Context) {
	id := c.Param("id")
	digests, _ := c.GetQueryArray("expected_ciphertext_sha256")
	if !taskID.MatchString(id) || len(digests) != 1 || !ciphertextDigest.MatchString(digests[0]) {
		c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_trial_artifact_identity"})
		return
	}
	s.exportDelivery(c, id, digests[0])
}

func (s *Service) exportDelivery(c *gin.Context, id, digest string) {
	s.archiveMu.RLock()
	defer s.archiveMu.RUnlock()
	ctx := c.Request.Context()
	environment := s.environment(ctx, false)
	if environment.Profile == nil || environment.missing("source") != "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "trial_environment_source"})
		return
	}
	root, err := s.readerRoot()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "restore_artifact_configuration"})
		return
	}
	defer root.Close()
	store := storage{reader: root}
	meta, raw, err := store.metadataBytes(id)
	handoff := newDeliveryHandoff(*environment.Profile, id, digest)
	if err != nil || !decodeDeliveryJSON(raw, &meta) || !handoff.matchesArtifact(meta, *environment.Profile) {
		c.JSON(http.StatusConflict, gin.H{"code": "restore_artifact_changed"})
		return
	}
	ciphertext, err := staging.OpenFile(ctx, root, meta.Receipt)
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"code": "restore_artifact_readback"})
		return
	}
	defer ciphertext.Close()
	var parts []deliveryPart
	if meta.Lite != nil {
		file, err := openLitePart(root, *meta.Lite)
		if err != nil {
			c.JSON(http.StatusConflict, gin.H{"code": "restore_artifact_readback"})
			return
		}
		defer file.Close()
		parts = append(parts, deliveryPart{*meta.Lite, file})
	}
	c.Header("Content-Disposition", `attachment; filename="backup-trial-`+id+`.tar"`)
	c.Header("Content-Type", transferMediaType)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "no-store")
	if err := writeDelivery(c.Writer, handoff, meta.Receipt, raw, ciphertext, parts...); err != nil || ctx.Err() != nil {
		if e := requestAudit(c); e != nil {
			e.Result = "failed"
		}
	}
}

type deliveryPart struct {
	receipt staging.Receipt
	content io.Reader
}

func writeDelivery(dst io.Writer, handoff deliveryHandoff, receipt staging.Receipt, raw []byte, ciphertext io.Reader, parts ...deliveryPart) error {
	bundle := tar.NewWriter(dst)
	data, err := json.Marshal(handoff)
	if err != nil {
		return err
	}
	for _, item := range []struct {
		name string
		data []byte
	}{
		{"handoff.json", data},
		{handoff.BackupID + ".receipt", raw},
	} {
		if err := bundle.WriteHeader(&tar.Header{Name: item.name, Mode: 0400, Size: int64(len(item.data)), Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}); err != nil {
			return err
		}
		if _, err := bundle.Write(item.data); err != nil {
			return err
		}
	}
	if err := bundle.WriteHeader(&tar.Header{Name: receipt.Name, Mode: 0400, Size: receipt.Size, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}); err != nil {
		return err
	}
	if _, err := io.CopyN(bundle, ciphertext, receipt.Size); err != nil {
		return err
	}
	for _, part := range parts {
		// GNU binary size fields allow a single entry to exceed USTAR's 8 GiB.
		if err := bundle.WriteHeader(&tar.Header{Name: part.receipt.Name, Mode: 0400, Size: part.receipt.Size, Typeflag: tar.TypeReg, Format: tar.FormatGNU}); err != nil {
			return err
		}
		hash := sha256.New()
		if _, err := io.CopyN(bundle, io.TeeReader(part.content, hash), part.receipt.Size); err != nil {
			return err
		}
		if hex.EncodeToString(hash.Sum(nil)) != part.receipt.SHA256 {
			return errTransfer
		}
	}
	return bundle.Close()
}

func checkedDeliveryEntry(bundle *tar.Reader, name string, limit int64) (int64, error) {
	entry, err := bundle.Next()
	if err != nil || entry.Name != name || entry.Typeflag != tar.TypeReg || entry.Format != tar.FormatUSTAR ||
		entry.Size <= 0 || entry.Size > limit {
		return 0, errTransfer
	}
	return entry.Size, nil
}

func decodeDeliveryJSON(data []byte, result any) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(result) == nil && decoder.Decode(new(any)) == io.EOF
}

type deliveryReader struct {
	io.Reader
	count int64
}

func (r *deliveryReader) Read(dst []byte) (int, error) {
	n, err := r.Reader.Read(dst)
	r.count += int64(n)
	return n, err
}

func tarEntrySize(size int64) int64 {
	return 512 + ((size + 511) / 512 * 512)
}

func readDeliveryHandoff(bundle *tar.Reader, expected trialEnvironment) (deliveryHandoff, error) {
	var handoff deliveryHandoff
	if _, err := checkedDeliveryEntry(bundle, "handoff.json", 16<<10); err != nil {
		return handoff, err
	}
	manifest, err := io.ReadAll(bundle)
	if err != nil || !decodeDeliveryJSON(manifest, &handoff) || !handoff.valid(expected) {
		return handoff, errTransfer
	}
	return handoff, nil
}

func receiveDelivery(ctx context.Context, root *os.Root, expected trialEnvironment, input io.Reader) (deliveryHandoff, error) {
	stream := &deliveryReader{Reader: input}
	bundle := tar.NewReader(stream)
	handoff, err := readDeliveryHandoff(bundle, expected)
	if err != nil {
		return handoff, err
	}
	manifestSize := stream.count - 512
	receiptName := handoff.BackupID + ".receipt"
	if _, err := checkedDeliveryEntry(bundle, receiptName, 2048); err != nil {
		return handoff, err
	}
	raw, err := io.ReadAll(bundle)
	var meta artifact
	if err != nil || !decodeDeliveryJSON(raw, &meta) || !handoff.matchesArtifact(meta, expected) {
		return handoff, errTransfer
	}
	indexLimit := int64(maxTrialCiphertext)
	if meta.Lite != nil {
		indexLimit = maxLiteMetadata + 1<<20
	}
	size, err := checkedDeliveryEntry(bundle, meta.Receipt.Name, indexLimit)
	if err != nil || size != meta.Receipt.Size {
		return handoff, errTransfer
	}
	stageDir := "delivery-" + newID()
	if err := root.Mkdir(stageDir, 0700); err != nil {
		return handoff, err
	}
	defer root.RemoveAll(stageDir)
	stage, err := root.OpenRoot(stageDir)
	if err != nil {
		return handoff, err
	}
	defer stage.Close()
	actual, err := staging.WriteUnpublishedFile(ctx, stage, meta.Receipt.Name, func(w io.Writer) error {
		_, err := io.Copy(w, bundle)
		return err
	})
	if err != nil || actual != meta.Receipt {
		return handoff, errTransfer
	}
	parts := []staging.Receipt{actual}
	expectedSize := tarEntrySize(manifestSize) + tarEntrySize(int64(len(raw))) + tarEntrySize(size) + 1024
	if meta.Lite != nil {
		part := *meta.Lite
		h, err := bundle.Next()
		if err != nil || h.Name != part.Name || h.Size != part.Size || h.Typeflag != tar.TypeReg || h.Format != tar.FormatGNU {
			return handoff, errTransfer
		}
		sealed, err := staging.WriteUnpublishedFile(ctx, stage, part.Name, func(w io.Writer) error {
			_, err := io.Copy(w, bundle)
			return err
		})
		if err != nil || sealed != part {
			return handoff, errTransfer
		}
		parts = append(parts, sealed)
		expectedSize += tarEntrySize(sealed.Size)
	}
	if _, err := bundle.Next(); err != io.EOF || stream.count != expectedSize {
		return handoff, errTransfer
	}
	var extra [1]byte
	if _, err := io.ReadFull(input, extra[:]); err != io.EOF {
		return handoff, errTransfer
	}
	record, err := staging.WriteUnpublishedFile(ctx, stage, receiptName, func(w io.Writer) error {
		_, err := w.Write(raw)
		return err
	})
	if err != nil {
		return handoff, err
	}
	if _, err := root.Lstat(receiptName); err == nil {
		existing, err := staging.OpenFile(ctx, root, record)
		if err != nil {
			return handoff, errTransferConflict
		}
		existing.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return handoff, err
	}
	for _, part := range append(parts, record) {
		if err := stage.Chmod(part.Name, 0440); err != nil {
			return handoff, err
		}
	}
	for _, part := range parts {
		if err := linkDelivery(ctx, root, stageDir, part); err != nil {
			return handoff, err
		}
	}
	// The restore reader opens the receipt first. Publish it only after the
	// original ciphertext is durably visible on the separate read-only mount.
	return handoff, linkDelivery(ctx, root, stageDir, record)
}

func linkDelivery(ctx context.Context, root *os.Root, stageDir string, receipt staging.Receipt) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := root.Link(stageDir+"/"+receipt.Name, receipt.Name); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		existing, err := staging.OpenFile(ctx, root, receipt)
		if err != nil {
			return errTransferConflict
		}
		existing.Close()
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
