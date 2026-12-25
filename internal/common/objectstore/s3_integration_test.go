//go:build integration

// arch-test:no-timeout-needed — a real object store on the real clock; go test bounds the run.
//
// arch-test:no-synctest — a real object store on the real clock.

package objectstore_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/minio/minio-go/v7"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	"github.com/leadkart/leadkart-go/internal/common/objectstore/objectstoretest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m, append(pgtest.GoleakOptions(), objectstoretest.GoleakOptions()...)...)
}

func TestS3_PutGetAndNoOverwrite(t *testing.T) {
	t.Parallel()
	s := objectstoretest.Start(t)
	store, _ := s.Bucket(t, "locked", minio.Compliance, 8)
	const key = "t/a/renditions/b.pdf"

	if err := store.Put(s.Ctx, key, []byte("first"), "application/pdf"); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := store.Put(s.Ctx, key, []byte("second"), "application/pdf"); !errors.Is(err, objectstore.ErrObjectExists) {
		t.Fatalf("second put: err = %v, want ErrObjectExists", err)
	}
	r, size, err := store.Get(s.Ctx, key)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer func() { _ = r.Close() }()
	body, err := io.ReadAll(r)
	if err != nil || string(body) != "first" || size != 5 {
		t.Fatalf("read %q size %d (%v), want the first body", body, size, err)
	}
	if _, _, err := store.Get(s.Ctx, "t/a/renditions/none.pdf"); !errors.Is(err, objectstore.ErrObjectNotFound) {
		t.Fatalf("missing object: err = %v, want ErrObjectNotFound", err)
	}
}

func TestS3_PutFileThenGetRoundTrips(t *testing.T) {
	t.Parallel()
	s := objectstoretest.Start(t)
	store, _ := s.Bucket(t, "exports", "", 0)
	path := filepath.Join(t.TempDir(), "leads.csv")
	if err := os.WriteFile(path, []byte("name\nasha\n"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := store.PutFile(s.Ctx, "t/a/exports/b", path, "text/csv"); err != nil {
		t.Fatalf("put file: %v", err)
	}
	r, size, err := store.Get(s.Ctx, "t/a/exports/b")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer func() { _ = r.Close() }()
	body, err := io.ReadAll(r)
	if err != nil || string(body) != "name\nasha\n" || size != int64(len(body)) {
		t.Fatalf("read %q size %d (%v), want the file", body, size, err)
	}
}

func TestS3_CheckRetention(t *testing.T) {
	t.Parallel()
	s := objectstoretest.Start(t)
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
		t.Run(c.name, func(t *testing.T) { // arch-test:serial — the cases share one test context
			store, _ := s.Bucket(t, c.bucket, c.mode, c.years)
			err := store.CheckRetention(s.Ctx, config.MinRetentionYears)
			if c.ok && err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if !c.ok && !errors.Is(err, objectstore.ErrRetentionNotConfigured) {
				t.Fatalf("err = %v, want ErrRetentionNotConfigured", err)
			}
		})
	}
}
