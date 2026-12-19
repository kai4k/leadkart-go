// Package adapters holds the documents module's outbound implementations (ADR 0091).
package adapters

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/documents/app"
)

const daysPerYear = 365

// S3ObjectStore is [app.ObjectStore] over one bucket of an S3-compatible service. Its key needs
// s3:PutObject, s3:GetObject, s3:GetObjectLockConfiguration and s3:GetBucketObjectLockConfiguration,
// nothing more: it never deletes, lists or makes a bucket.
type S3ObjectStore struct {
	client *minio.Client
	bucket string
}

var _ app.ObjectStore = (*S3ObjectStore)(nil)

// NewS3ObjectStore builds the store; it does not connect. The configured region is used as it is, so
// the client never asks the service for it (the key may not).
func NewS3ObjectStore(cfg config.ObjectStoreConfig) (*S3ObjectStore, error) {
	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		Secure: cfg.UseTLS,
		Region: cfg.Region,
	})
	if err != nil {
		return nil, fmt.Errorf("documents: object store client: %w", err)
	}
	return &S3ObjectStore{client: client, bucket: cfg.Bucket}, nil
}

// Put implements [app.ObjectStore]. The write is conditional (If-None-Match: *), so a key is written
// once; Content-MD5 is required by a bucket with Object Lock.
func (s *S3ObjectStore) Put(ctx context.Context, key string, body []byte, contentType string) error {
	opts := minio.PutObjectOptions{ContentType: contentType, SendContentMd5: true}
	opts.SetMatchETagExcept("*")
	_, err := s.client.PutObject(ctx, s.bucket, key, bytes.NewReader(body), int64(len(body)), opts)
	if minio.ToErrorResponse(err).Code == "PreconditionFailed" {
		return app.ErrObjectExists
	}
	if err != nil {
		return fmt.Errorf("documents: put object %s: %w", key, err)
	}
	return nil
}

// Get implements [app.ObjectStore]. The caller closes the reader.
func (s *S3ObjectStore) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	obj, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, 0, fmt.Errorf("documents: get object %s: %w", key, err)
	}
	info, err := obj.Stat()
	if err != nil {
		_ = obj.Close()
		if minio.ToErrorResponse(err).Code == minio.NoSuchKey {
			return nil, 0, app.ErrObjectNotFound
		}
		return nil, 0, fmt.Errorf("documents: stat object %s: %w", key, err)
	}
	return obj, info.Size, nil
}

// CheckRetention implements [app.ObjectStore].
func (s *S3ObjectStore) CheckRetention(ctx context.Context, minYears int) error {
	lock, mode, validity, unit, err := s.client.GetObjectLockConfig(ctx, s.bucket)
	if minio.ToErrorResponse(err).Code == "ObjectLockConfigurationNotFoundError" {
		return app.ErrRetentionNotConfigured
	}
	if err != nil {
		return fmt.Errorf("documents: read object lock configuration of bucket %s: %w", s.bucket, err)
	}
	if lock != "Enabled" || mode == nil || *mode != minio.Compliance || validity == nil || unit == nil {
		return app.ErrRetentionNotConfigured
	}
	days := uint(minYears) * daysPerYear
	got := *validity
	if *unit == minio.Years {
		got *= daysPerYear
	}
	if got < days {
		return app.ErrRetentionNotConfigured
	}
	return nil
}

// UnconfiguredObjectStore is the store of a development run with no object store set: every call
// fails, so only what needs the store does. Production refuses to start without one (config.Validate).
type UnconfiguredObjectStore struct{}

var _ app.ObjectStore = UnconfiguredObjectStore{}

var errUnconfigured = errors.New("documents: no object store is configured (LEADKART_OBJECT_STORE__ENDPOINT)")

// Put implements [app.ObjectStore].
func (UnconfiguredObjectStore) Put(context.Context, string, []byte, string) error {
	return errUnconfigured
}

// Get implements [app.ObjectStore].
func (UnconfiguredObjectStore) Get(context.Context, string) (io.ReadCloser, int64, error) {
	return nil, 0, errUnconfigured
}

// CheckRetention implements [app.ObjectStore].
func (UnconfiguredObjectStore) CheckRetention(context.Context, int) error { return errUnconfigured }
