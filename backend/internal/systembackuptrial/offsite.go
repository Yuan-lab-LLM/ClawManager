package systembackuptrial

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/s3utils"
)

// The durable receipt belongs to the local backup. Never persist credentials,
// signed URLs, or error bodies from the storage provider in task history.
type offsiteCopy struct {
	Status      string `json:"status"`
	Binding     string `json:"binding"`
	Destination string `json:"destination,omitempty"`
	Version     string `json:"version,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	Size        int64  `json:"size,omitempty"`
	RetryAfter  int64  `json:"retry_after_ms,omitempty"`
}

func (c *offsiteCopy) ready() bool {
	return c == nil || (c.Status == "verified" && c.Version != "" && c.Version != "null" && c.Size > 0 &&
		ciphertextDigest.MatchString(c.SHA256) && ciphertextDigest.MatchString(c.Destination) && ciphertextDigest.MatchString(c.Binding))
}

func offsiteBinding(p trialEnvironment) string {
	parts := []any{newDeliveryHandoff(p, "", ""), p.Source.OffsiteSecret}
	if p.Source.OffsiteEndpoint != "" {
		parts = append(parts, p.Source.OffsiteEndpoint)
	}
	data, _ := json.Marshal(parts)
	return sourceMaterialSHA256(data)
}

type offsiteStore struct {
	client              *minio.Client
	bucket, destination string
}

type offsiteConfig struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
}

func (config offsiteConfig) store(transport http.RoundTripper) (offsiteStore, error) {
	if config.Endpoint == "" || config.Region == "" || config.AccessKey == "" || config.SecretKey == "" || s3utils.CheckValidBucketNameStrict(config.Bucket) != nil {
		return offsiteStore{}, errConfig
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	client, err := minio.New(config.Endpoint, &minio.Options{
		Secure: true, Region: config.Region, Transport: transport, MaxRetries: 2,
		Creds: credentials.NewStaticV4(config.AccessKey, config.SecretKey, ""),
	})
	if err != nil {
		return offsiteStore{}, errConfig
	}
	destination, _ := json.Marshal([]string{config.Endpoint, config.Region, config.Bucket})
	return offsiteStore{client, config.Bucket, sourceMaterialSHA256(destination)}, nil
}

func offsiteKey(p trialEnvironment, id string) string {
	return "clawmanager/" + profilePlacementID(p) + "/" + id + ".tar"
}

func (store offsiteStore) upload(ctx context.Context, key string, size int64, write func(io.Writer) error, receipt *offsiteCopy) error {
	// Backpressure bounds memory without writing another archive to the PVC.
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	hash := sha256.New()
	go func() {
		err := write(io.MultiWriter(writer, hash))
		writer.CloseWithError(err)
		done <- err
	}()
	info, err := store.client.PutObject(ctx, store.bucket, key, reader, size, minio.PutObjectOptions{ContentType: transferMediaType, NumThreads: 1})
	reader.Close()
	writeErr := <-done
	if err != nil || writeErr != nil || info.Size != size || info.VersionID == "" || info.VersionID == "null" {
		return errTransfer
	}
	body, meta, _, err := (minio.Core{Client: store.client}).GetObject(ctx, store.bucket, key, minio.GetObjectOptions{VersionID: info.VersionID})
	if err != nil {
		return errReadback
	}
	defer body.Close()
	actual := sha256.New()
	n, err := io.Copy(actual, io.LimitReader(body, size+1))
	digest := hex.EncodeToString(hash.Sum(nil))
	if err != nil || n != size || meta.VersionID != info.VersionID || hex.EncodeToString(actual.Sum(nil)) != digest {
		return errReadback
	}
	receipt.Status, receipt.Version, receipt.Size, receipt.SHA256 = "verified", info.VersionID, size, digest
	receipt.RetryAfter = 0
	return nil
}

func (s *Service) copyOffsite(ctx context.Context, p trialEnvironment, e historyEntry, store offsiteStore) offsiteCopy {
	result := offsiteCopy{Status: "failed", Binding: e.Offsite.Binding, Destination: e.Offsite.Destination}
	if store.client == nil || p.Side != "source" || p.Source.OffsiteSecret == "" || result.Binding != offsiteBinding(p) ||
		(result.Destination != "" && result.Destination != store.destination) ||
		!taskID.MatchString(e.ID) || e.ID != e.BackupID || e.Kind != "backup" || e.Status != "succeeded" || !e.Verified {
		return result
	}
	result.Destination = store.destination
	versions, err := store.client.GetBucketVersioning(ctx, store.bucket)
	if err != nil || !versions.Enabled() {
		return result
	}
	err = s.streamDelivery(ctx, p, e.ID, &e, func(size int64, write func(io.Writer) error) error {
		return store.upload(ctx, offsiteKey(p, e.ID), size, write, &result)
	})
	if err != nil {
		result.Status = "failed"
	}
	return result
}

// Versioned objects cannot be overwritten in place. Require the exact version
// that passed a full readback, including when resuming an interrupted deletion.
func (s *Service) offsiteAvailable(ctx context.Context, e historyEntry) bool {
	c := e.Offsite
	if c == nil {
		return true
	}
	p, err := s.environmentProfile()
	if err != nil || p.Side != "source" || !c.ready() || c.Binding != offsiteBinding(p) {
		return false
	}
	store, err := s.configuredOffsite(ctx, p, nil)
	if err != nil || store.destination != c.Destination {
		return false
	}
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return store.hasVersion(probe, offsiteKey(p, e.ID), c)
}

func (store offsiteStore) hasVersion(probe context.Context, key string, c *offsiteCopy) bool {
	meta, err := store.client.StatObject(probe, store.bucket, key, minio.StatObjectOptions{VersionID: c.Version})
	return err == nil && meta.Size == c.Size && meta.VersionID == c.Version
}
