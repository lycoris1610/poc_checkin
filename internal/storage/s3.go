package storage

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3Config configures an S3-compatible bucket: AWS S3, Cloudflare R2, MinIO.
type S3Config struct {
	Endpoint        string // host[:port], no scheme: s3.amazonaws.com, <account>.r2.cloudflarestorage.com, minio:9000
	Region          string // us-east-1 by default; "auto" for R2
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	UseSSL          bool
	PathStyle       bool   // bucket in the path (MinIO), not in the host name
	Prefix          string // optional key prefix inside the bucket, e.g. "photos/"
	// PresignDownloads makes GET /attachments/{id} redirect to a 5-minute
	// presigned URL instead of streaming through the API. Only turn it on when
	// phones can reach the endpoint.
	PresignDownloads bool
}

// S3 stores objects in an S3-compatible bucket.
type S3 struct {
	client  *minio.Client
	bucket  string
	prefix  string
	presign bool
}

// NewS3 connects and checks the bucket exists, so a wrong setting fails at
// startup rather than on the first upload.
func NewS3(ctx context.Context, cfg S3Config) (*S3, error) {
	lookup := minio.BucketLookupAuto
	if cfg.PathStyle {
		lookup = minio.BucketLookupPath
	}
	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		Secure:       cfg.UseSSL,
		Region:       cfg.Region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, fmt.Errorf("s3 %s: %w", cfg.Endpoint, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ok, err := client.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		return nil, fmt.Errorf("s3 bucket %q at %s: %w", cfg.Bucket, cfg.Endpoint, err)
	}
	if !ok {
		return nil, fmt.Errorf("s3 bucket %q does not exist at %s", cfg.Bucket, cfg.Endpoint)
	}
	prefix := strings.Trim(cfg.Prefix, "/")
	if prefix != "" {
		prefix += "/"
	}
	return &S3{client: client, bucket: cfg.Bucket, prefix: prefix, presign: cfg.PresignDownloads}, nil
}

func (s *S3) object(key string) (string, error) {
	if !ValidKey(key) {
		return "", fmt.Errorf("storage: invalid key %q", key)
	}
	return s.prefix + key, nil
}

// Put uploads r. S3 makes an object visible only once fully written.
func (s *S3) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	name, err := s.object(key)
	if err != nil {
		return err
	}
	info, err := s.client.PutObject(ctx, s.bucket, name, r, size, minio.PutObjectOptions{ContentType: contentType})
	if err != nil {
		return err
	}
	if size >= 0 && info.Size != size {
		return fmt.Errorf("storage: wrote %d bytes, expected %d", info.Size, size)
	}
	return nil
}

func (s *S3) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	name, err := s.object(key)
	if err != nil {
		return nil, err
	}
	obj, err := s.client.GetObject(ctx, s.bucket, name, minio.GetObjectOptions{})
	if err != nil {
		return nil, notFound(err)
	}
	// GetObject is lazy: Stat makes the request, so a missing key shows here.
	if _, err := obj.Stat(); err != nil {
		obj.Close()
		return nil, notFound(err)
	}
	return obj, nil
}

func (s *S3) URL(ctx context.Context, key string, ttl time.Duration) (string, error) {
	if !s.presign {
		return "", ErrNoURL
	}
	name, err := s.object(key)
	if err != nil {
		return "", err
	}
	u, err := s.client.PresignedGetObject(ctx, s.bucket, name, ttl, nil)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func notFound(err error) error {
	if minio.ToErrorResponse(err).Code == minio.NoSuchKey {
		return ErrNotFound
	}
	return err
}
