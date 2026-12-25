//go:build integration

package objectstoretest

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
)

// The endpoint and throwaway credentials of lk-testminio. LK_TEST_OBJECT_STORE_ENDPOINT moves the endpoint.
const (
	defaultEndpoint = "127.0.0.1:9100"
	accessKey       = "leadkart-test"
	secretKey       = "leadkart-test-object-store" //nolint:gosec // loopback-only test service
)

// GoleakOptions ignores the object store client's idle connections: the server outlives the test binary and
// the client keeps them for a minute, with no way to close them through objectstore.S3.
func GoleakOptions() []goleak.Option {
	return []goleak.Option{
		goleak.IgnoreAnyFunction("net/http.(*persistConn).readLoop"),
		goleak.IgnoreAnyFunction("net/http.(*persistConn).writeLoop"),
	}
}

// Service is the test object store and an administrator's client of it.
type Service struct {
	Ctx   context.Context
	Admin *minio.Client
	cfg   config.ObjectStoreConfig
}

// Start connects to the test object store and fails t when it is not running.
func Start(t *testing.T) Service {
	t.Helper()
	ctx := t.Context()
	cfg := config.ObjectStoreConfig{
		Endpoint: cmp.Or(os.Getenv("LK_TEST_OBJECT_STORE_ENDPOINT"), defaultEndpoint),
		Region:   "us-east-1", AccessKeyID: accessKey, SecretAccessKey: secretKey,
	}
	admin, err := minio.New(cfg.Endpoint, &minio.Options{Creds: credentials.NewStaticV4(accessKey, secretKey, ""), Region: cfg.Region})
	if err != nil {
		t.Fatalf("admin client: %v", err)
	}
	probe, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := admin.ListBuckets(probe); err != nil {
		t.Fatalf("test object store at %s is unreachable, run `task testdb:up`: %v", cfg.Endpoint, err)
	}
	return Service{Ctx: ctx, Admin: admin, cfg: cfg}
}

// Bucket makes a bucket of t's own, with Object Lock and a default retention of years when mode is set, and
// returns the store over it and the bucket's name: prefix plus a random suffix.
func (s Service) Bucket(t *testing.T, prefix string, mode minio.RetentionMode, years uint) (*objectstore.S3, string) {
	t.Helper()
	var name string
	var err error
	// MinIO has refused Object Lock on a bucket it had just made with it (seen once in CI, soon after start),
	// so a failed attempt starts again on a new bucket.
	for range 3 {
		name = prefix + "-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
		if err = s.makeBucket(name, mode, years); err == nil {
			break
		}
		t.Logf("bucket %s: %v", name, err)
	}
	if err != nil {
		t.Fatalf("bucket: %v", err)
	}
	t.Cleanup(func() { s.remove(context.WithoutCancel(s.Ctx), name) })
	cfg := s.cfg
	cfg.Bucket = name
	store, err := objectstore.NewS3(cfg)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	return store, name
}

func (s Service) makeBucket(name string, mode minio.RetentionMode, years uint) error {
	if err := s.Admin.MakeBucket(s.Ctx, name, minio.MakeBucketOptions{ObjectLocking: mode != ""}); err != nil {
		return fmt.Errorf("make bucket: %w", err)
	}
	if mode == "" {
		return nil
	}
	unit := minio.Years
	if err := s.Admin.SetObjectLockConfig(s.Ctx, name, &mode, &years, &unit); err != nil {
		return fmt.Errorf("set object lock: %w", err)
	}
	return nil
}

// remove empties and drops a bucket, as far as the store allows.
// shortcut: an object kept under COMPLIANCE lock cannot be deleted, so its bucket stays until the service
// restarts (its data is on a tmpfs); sweep from outside the store if a long-running one ever fills up.
func (s Service) remove(ctx context.Context, bucket string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for o := range s.Admin.ListObjects(ctx, bucket, minio.ListObjectsOptions{Recursive: true, WithVersions: true}) {
		_ = s.Admin.RemoveObject(ctx, bucket, o.Key, minio.RemoveObjectOptions{VersionID: o.VersionID, GovernanceBypass: true})
	}
	_ = s.Admin.RemoveBucket(ctx, bucket)
}
