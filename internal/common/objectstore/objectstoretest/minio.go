// Package objectstoretest runs a real S3-compatible service for integration tests.
package objectstoretest

import (
	"context"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	tcminio "github.com/testcontainers/testcontainers-go/modules/minio"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
)

// The official minio/minio images are no longer anonymously pullable; this is Chainguard's build,
// the one docker/compose.yml runs.
const image = "cgr.dev/chainguard/minio:latest@sha256:a9e0dbb756a51d4fdbf529f1b8918ef497578517cb964d9a1c57ab7978dacd4a"

// Service is one running object store and an administrator's client of it.
type Service struct {
	Ctx   context.Context
	Admin *minio.Client
	cfg   config.ObjectStoreConfig
}

// Start runs the service until t ends.
func Start(t *testing.T) Service {
	t.Helper()
	ctx := t.Context()
	c, err := tcminio.Run(ctx, image)
	if err != nil {
		t.Fatalf("start minio: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.WithoutCancel(ctx)) })
	endpoint, err := c.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("endpoint: %v", err)
	}
	cfg := config.ObjectStoreConfig{
		Endpoint: endpoint, Region: "us-east-1", AccessKeyID: c.Username, SecretAccessKey: c.Password,
	}
	admin, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(c.Username, c.Password, ""), Region: cfg.Region})
	if err != nil {
		t.Fatalf("admin client: %v", err)
	}
	return Service{Ctx: ctx, Admin: admin, cfg: cfg}
}

// Bucket makes a bucket, with Object Lock and a default retention of years when mode is set, and
// returns the store over it.
func (s Service) Bucket(t *testing.T, name string, mode minio.RetentionMode, years uint) *objectstore.S3 {
	t.Helper()
	if err := s.Admin.MakeBucket(s.Ctx, name, minio.MakeBucketOptions{ObjectLocking: mode != ""}); err != nil {
		t.Fatalf("make bucket: %v", err)
	}
	if mode != "" {
		unit := minio.Years
		if err := s.Admin.SetObjectLockConfig(s.Ctx, name, &mode, &years, &unit); err != nil {
			t.Fatalf("set object lock: %v", err)
		}
	}
	cfg := s.cfg
	cfg.Bucket = name
	store, err := objectstore.NewS3(cfg)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	return store
}
