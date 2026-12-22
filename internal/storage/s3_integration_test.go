//go:build integration

package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// s3Identity makes SeaweedFS check signatures, so wrong credentials fail.
const s3Identity = `{"identities":[{"name":"it","credentials":[{"accessKey":"itaccess","secretKey":"itsecretkey"}],
  "actions":["Admin","Read","Write","List","Tagging"]}]}`

// TestS3 runs the driver against SeaweedFS, an open-source S3-compatible
// server (MinIO no longer publishes free container images).
func TestS3(t *testing.T) {
	ctx := context.Background()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "chrislusf/seaweedfs:4.59",
			Cmd:          []string{"server", "-s3", "-s3.config=/etc/s3.json", "-dir=/data"},
			ExposedPorts: []string{"8333/tcp"},
			Files:        []testcontainers.ContainerFile{{Reader: strings.NewReader(s3Identity), ContainerFilePath: "/etc/s3.json", FileMode: 0o644}},
			WaitingFor:   wait.ForListeningPort("8333/tcp").WithStartupTimeout(90 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		t.Fatal("start seaweedfs (is Docker running?):", err)
	}
	t.Cleanup(func() { _ = c.Terminate(ctx) })
	endpoint, err := c.PortEndpoint(ctx, "8333/tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := S3Config{Endpoint: endpoint, Region: "us-east-1", Bucket: "photos", AccessKeyID: "itaccess",
		SecretAccessKey: "itsecretkey", PathStyle: true, Prefix: "/prod/"}

	if _, err := NewS3(ctx, cfg); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("missing bucket should fail at startup: %v", err)
	}
	admin, _ := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4("itaccess", "itsecretkey", ""), BucketLookup: minio.BucketLookupPath})
	// The S3 port opens a moment before the filer behind it is ready.
	for i := 0; ; i++ {
		if err = admin.MakeBucket(ctx, "photos", minio.MakeBucketOptions{}); err == nil || i == 30 {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		t.Fatal(err)
	}
	bad := cfg
	bad.SecretAccessKey = "wrong-secret"
	if _, err := NewS3(ctx, bad); err == nil {
		t.Fatal("wrong credentials should fail at startup")
	}

	s, err := NewS3(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	key := "checkins/2026/12/abc/photo.jpg"
	data := bytes.Repeat([]byte("jpeg"), 5000)
	if err := s.Put(ctx, key, bytes.NewReader(data), int64(len(data)), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "../escape", bytes.NewReader(data), 1, "image/jpeg"); err == nil {
		t.Fatal("invalid key accepted")
	}
	rc, err := s.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, data) {
		t.Fatal("content differs")
	}
	// Stored under the prefix, with its content type.
	info, err := admin.StatObject(ctx, "photos", "prod/"+key, minio.StatObjectOptions{})
	if err != nil || info.ContentType != "image/jpeg" {
		t.Fatalf("object under prefix: %+v %v", info, err)
	}
	if _, err := s.Open(ctx, "checkins/none.jpg"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing object: %v", err)
	}

	if _, err := s.URL(ctx, key, time.Minute); !errors.Is(err, ErrNoURL) {
		t.Fatalf("without presigning, downloads are streamed: %v", err)
	}
	cfg.PresignDownloads = true
	ps, err := NewS3(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	u, err := ps.URL(ctx, key, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !bytes.Equal(body, data) {
		t.Fatalf("presigned GET: %d, %d bytes", res.StatusCode, len(body))
	}
}
