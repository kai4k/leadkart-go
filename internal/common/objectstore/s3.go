package objectstore

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/leadkart/leadkart-go/internal/common/config"
)

const daysPerYear = 365

// S3 is one bucket of an S3-compatible service. Its key needs
// s3:PutObject, s3:GetObject, s3:GetObjectLockConfiguration and s3:GetBucketObjectLockConfiguration,
// nothing more: it never deletes, lists or makes a bucket.
type S3 struct {
	client *minio.Client
	bucket string
}

// NewS3 builds the store; it does not connect. The configured region is used as it is, so
// the client never asks the service for it (the key may not).
func NewS3(cfg config.ObjectStoreConfig) (*S3, error) {
	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		Secure: cfg.UseTLS,
		Region: cfg.Region,
	})
	if err != nil {
		return nil, fmt.Errorf("objectstore: object store client: %w", err)
	}
	return &S3{client: client, bucket: cfg.Bucket}, nil
}

// Put writes body under a key that holds nothing yet (ErrObjectExists otherwise). The write is conditional (If-None-Match: *), so a key is written
// once; Content-MD5 is required by a bucket with Object Lock.
func (s *S3) Put(ctx context.Context, key string, body []byte, contentType string) error {
	opts := minio.PutObjectOptions{ContentType: contentType, SendContentMd5: true}
	opts.SetMatchETagExcept("*")
	_, err := s.client.PutObject(ctx, s.bucket, key, bytes.NewReader(body), int64(len(body)), opts)
	if minio.ToErrorResponse(err).Code == "PreconditionFailed" {
		return ErrObjectExists
	}
	if err != nil {
		return fmt.Errorf("objectstore: put object %s: %w", key, err)
	}
	return nil
}

// PutFile streams the file at path to key, with no retention: a temporary file of a bucket whose
// lifecycle removes it.
func (s *S3) PutFile(ctx context.Context, key, path, contentType string) error {
	if _, err := s.client.FPutObject(ctx, s.bucket, key, path, minio.PutObjectOptions{ContentType: contentType}); err != nil {
		return fmt.Errorf("objectstore: put file %s: %w", key, err)
	}
	return nil
}

// Get opens the object of key and tells its size (ErrObjectNotFound). The caller closes the reader.
func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	obj, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, 0, fmt.Errorf("objectstore: get object %s: %w", key, err)
	}
	info, err := obj.Stat()
	if err != nil {
		_ = obj.Close()
		if minio.ToErrorResponse(err).Code == minio.NoSuchKey {
			return nil, 0, ErrObjectNotFound
		}
		return nil, 0, fmt.Errorf("objectstore: stat object %s: %w", key, err)
	}
	return obj, info.Size, nil
}

// CheckRetention fails unless the bucket's default retention is Object Lock in compliance mode for at
// least minYears (ErrRetentionNotConfigured).
func (s *S3) CheckRetention(ctx context.Context, minYears int) error {
	lock, mode, validity, unit, err := s.client.GetObjectLockConfig(ctx, s.bucket)
	if minio.ToErrorResponse(err).Code == "ObjectLockConfigurationNotFoundError" {
		return ErrRetentionNotConfigured
	}
	if err != nil {
		return fmt.Errorf("objectstore: read object lock configuration of bucket %s: %w", s.bucket, err)
	}
	if lock != "Enabled" || mode == nil || *mode != minio.Compliance || validity == nil || unit == nil {
		return ErrRetentionNotConfigured
	}
	days := uint(minYears) * daysPerYear
	got := *validity
	if *unit == minio.Years {
		got *= daysPerYear
	}
	if got < days {
		return ErrRetentionNotConfigured
	}
	return nil
}
