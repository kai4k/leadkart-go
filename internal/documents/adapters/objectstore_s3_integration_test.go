//go:build integration

package adapters_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	tcminio "github.com/testcontainers/testcontainers-go/modules/minio"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/app"
)

// The official minio/minio images are no longer anonymously pullable; this is Chainguard's build,
// the one docker/compose.yml runs.
const minioImage = "cgr.dev/chainguard/minio:latest@sha256:a9e0dbb756a51d4fdbf529f1b8918ef497578517cb964d9a1c57ab7978dacd4a"

type testStore struct {
	ctx   context.Context
	cfg   config.ObjectStoreConfig
	admin *minio.Client
}

func startStore(t *testing.T) testStore {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	t.Cleanup(cancel)
	c, err := tcminio.Run(ctx, minioImage)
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
	return testStore{ctx: ctx, cfg: cfg, admin: admin}
}

// bucket makes a bucket, with Object Lock and a default retention of years when mode is set, and
// returns the store over it.
func (s testStore) bucket(t *testing.T, name string, mode minio.RetentionMode, years uint) *adapters.S3ObjectStore {
	t.Helper()
	if err := s.admin.MakeBucket(s.ctx, name, minio.MakeBucketOptions{ObjectLocking: mode != ""}); err != nil {
		t.Fatalf("make bucket: %v", err)
	}
	if mode != "" {
		unit := minio.Years
		if err := s.admin.SetObjectLockConfig(s.ctx, name, &mode, &years, &unit); err != nil {
			t.Fatalf("set object lock: %v", err)
		}
	}
	cfg := s.cfg
	cfg.Bucket = name
	store, err := adapters.NewS3ObjectStore(cfg)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	return store
}

func TestS3ObjectStore_PutGetAndNoOverwrite(t *testing.T) {
	t.Parallel()
	s := startStore(t)
	store := s.bucket(t, "locked", minio.Compliance, 8)
	const key = "t/a/renditions/b.pdf"

	if err := store.Put(s.ctx, key, []byte("first"), "application/pdf"); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := store.Put(s.ctx, key, []byte("second"), "application/pdf"); !errors.Is(err, app.ErrObjectExists) {
		t.Fatalf("second put: err = %v, want ErrObjectExists", err)
	}
	r, size, err := store.Get(s.ctx, key)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer func() { _ = r.Close() }()
	body, err := io.ReadAll(r)
	if err != nil || string(body) != "first" || size != 5 {
		t.Fatalf("read %q size %d (%v), want the first body", body, size, err)
	}
	if _, _, err := store.Get(s.ctx, "t/a/renditions/none.pdf"); !errors.Is(err, app.ErrObjectNotFound) {
		t.Fatalf("missing object: err = %v, want ErrObjectNotFound", err)
	}
}

func TestS3ObjectStore_CheckRetention(t *testing.T) {
	t.Parallel()
	s := startStore(t)
	cases := []struct {
		name, bucket string
		mode         minio.RetentionMode
		years        uint
		ok           bool
	}{
		{"compliance for 8 years", "compliance", minio.Compliance, 8, true},
		{"compliance too short", "short", minio.Compliance, 7, false},
		{"governance mode", "governance", minio.Governance, 8, false},
		{"no object lock", "open", "", 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { // arch-test:serial — the cases share one object store container
			err := s.bucket(t, c.bucket, c.mode, c.years).CheckRetention(s.ctx, config.MinRetentionYears)
			if c.ok && err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if !c.ok && !errors.Is(err, app.ErrRetentionNotConfigured) {
				t.Fatalf("err = %v, want ErrRetentionNotConfigured", err)
			}
		})
	}
}
