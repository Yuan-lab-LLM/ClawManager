package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"

	"clawreef/internal/config"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type ObjectStorageService interface {
	PutObject(ctx context.Context, objectKey string, body []byte, contentType string) error
	GetObject(ctx context.Context, objectKey string) ([]byte, error)
}

type objectStorageService struct {
	minioClient *minio.Client
	bucket      string
	basePath    string
	localPath   string
}

func NewObjectStorageService(cfg config.ObjectStorageConfig) (ObjectStorageService, error) {
	service := &objectStorageService{
		bucket:    strings.TrimSpace(cfg.Bucket),
		basePath:  strings.Trim(strings.TrimSpace(cfg.BasePath), "/"),
		localPath: strings.TrimSpace(cfg.LocalFallback),
	}
	if service.localPath == "" {
		service.localPath = ".data/object-storage"
	}
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return service, nil
	}

	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure:       cfg.UseSSL,
		Region:       cfg.Region,
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to initialize object storage client: %w", err)
	}
	service.minioClient = client
	return service, nil
}

func (s *objectStorageService) PutObject(ctx context.Context, objectKey string, body []byte, contentType string) error {
	if s.minioClient == nil {
		target := filepath.Join(s.localPath, filepath.FromSlash(s.resolveObjectKey(objectKey)))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("failed to prepare local object storage directory: %w", err)
		}
		// Publish complete objects atomically; concurrent content-addressed
		// uploads must not tear an object already referenced by committed SQL.
		temporary, err := os.CreateTemp(filepath.Dir(target), ".object-")
		if err != nil {
			return err
		}
		name := temporary.Name()
		defer os.Remove(name)
		if _, err = temporary.Write(body); err != nil {
			temporary.Close()
			return err
		}
		if err = temporary.Sync(); err != nil {
			temporary.Close()
			return err
		}
		if err = temporary.Close(); err != nil {
			return err
		}
		if err = os.Rename(name, target); err != nil {
			return err
		}
		directory, err := os.Open(filepath.Dir(target))
		if err != nil {
			return err
		}
		defer directory.Close()
		return directory.Sync()
	}

	exists, err := s.minioClient.BucketExists(ctx, s.bucket)
	if err != nil {
		return fmt.Errorf("failed to check object storage bucket: %w", err)
	}
	if !exists {
		if err := s.minioClient.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{}); err != nil {
			return fmt.Errorf("failed to create object storage bucket: %w", err)
		}
	}
	_, err = s.minioClient.PutObject(ctx, s.bucket, s.resolveObjectKey(objectKey), bytes.NewReader(body), int64(len(body)), minio.PutObjectOptions{
		ContentType: contentType,
	})
	if err != nil {
		return fmt.Errorf("failed to upload object: %w", err)
	}
	return nil
}

func (s *objectStorageService) GetObject(ctx context.Context, objectKey string) ([]byte, error) {
	if s.minioClient == nil {
		target := filepath.Join(s.localPath, filepath.FromSlash(s.resolveObjectKey(objectKey)))
		content, err := os.ReadFile(target)
		if err != nil {
			return nil, fmt.Errorf("failed to read local object storage object: %w", err)
		}
		return content, nil
	}

	reader, err := s.minioClient.GetObject(ctx, s.bucket, s.resolveObjectKey(objectKey), minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to open object: %w", err)
	}
	defer reader.Close()
	content, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("failed to read object: %w", err)
	}
	return content, nil
}

func (s *objectStorageService) resolveObjectKey(objectKey string) string {
	objectKey = strings.Trim(strings.TrimSpace(objectKey), "/")
	if s.basePath == "" {
		return objectKey
	}
	return s.basePath + "/" + objectKey
}

// Only internally generated image object keys are accepted by these new APIs.
func validateImageObjectKey(key string) error {
	if !strings.HasPrefix(key, "gateway-images/") || !imageArtifactIDPattern.MatchString(strings.TrimPrefix(key, "gateway-images/")) {
		return ErrImageArtifactUnavailable
	}
	return nil
}

func (s *objectStorageService) GetObjectLimited(ctx context.Context, key string, limit int64) ([]byte, error) {
	if err := validateImageObjectKey(key); err != nil {
		return nil, err
	}
	if limit <= 0 || limit == math.MaxInt64 {
		return nil, ErrImageArtifactUnavailable
	}
	data, err := s.readObjectLimited(ctx, key, limit)
	if errors.Is(err, errObjectTooLarge) {
		return nil, ErrImageArtifactUnavailable
	}
	return data, err
}

var errObjectTooLarge = errors.New("object exceeds the requested read limit")

// SkillBackupObjectReader uses the configured skill store without loading more
// than the recorded archive size. The trial caller validates which keys it owns.
func SkillBackupObjectReader(storage ObjectStorageService) func(context.Context, string, int64) ([]byte, error) {
	service, ok := storage.(*objectStorageService)
	if !ok {
		return nil
	}
	return service.readObjectLimited
}

func (s *objectStorageService) readObjectLimited(ctx context.Context, key string, limit int64) ([]byte, error) {
	resolved := s.resolveObjectKey(key)
	if limit <= 0 || limit == math.MaxInt64 || !fs.ValidPath(resolved) || strings.ContainsAny(resolved, "\\:") {
		return nil, fmt.Errorf("invalid bounded object read")
	}
	var reader io.ReadCloser
	var err error
	if s.minioClient == nil {
		root, openErr := os.OpenRoot(s.localPath)
		if openErr != nil {
			return nil, openErr
		}
		defer root.Close()
		reader, err = root.Open(resolved)
	} else {
		reader, err = s.minioClient.GetObject(ctx, s.bucket, resolved, minio.GetObjectOptions{})
	}
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if int64(len(data)) > limit {
		clear(data)
		return nil, errObjectTooLarge
	}
	return data, err
}

func (s *objectStorageService) DeleteObject(ctx context.Context, key string) error {
	if err := validateImageObjectKey(key); err != nil {
		return err
	}
	if s.minioClient != nil {
		return s.minioClient.RemoveObject(ctx, s.bucket, s.resolveObjectKey(key), minio.RemoveObjectOptions{})
	}
	err := os.Remove(filepath.Join(s.localPath, filepath.FromSlash(s.resolveObjectKey(key))))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// DeleteObservabilityObject accepts only generated owner-scoped encrypted keys.
func (s *objectStorageService) DeleteObservabilityObject(ctx context.Context, key string) error {
	parts := strings.Split(key, "/")
	if len(parts) != 4 || parts[0] != "observability" || parts[1] != "v1" {
		return fmt.Errorf("invalid observability object key")
	}
	for _, part := range parts[2:] {
		if len(part) != 64 {
			return fmt.Errorf("invalid observability digest")
		}
		for _, ch := range part {
			if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
				return fmt.Errorf("invalid observability digest")
			}
		}
	}
	if s.minioClient != nil {
		return s.minioClient.RemoveObject(ctx, s.bucket, s.resolveObjectKey(key), minio.RemoveObjectOptions{})
	}
	err := os.Remove(filepath.Join(s.localPath, filepath.FromSlash(s.resolveObjectKey(key))))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
