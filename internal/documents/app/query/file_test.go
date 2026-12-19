package query_test

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file/filetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type keyed map[string]string

func (k keyed) Get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	return io.NopCloser(strings.NewReader(k[key])), int64(len(k[key])), nil
}

func TestFileReads_KeepToTheCompany(t *testing.T) {
	t.Parallel()
	files := filetest.NewFakeRepository()
	tid := tenant.ID(uuid.NewString())
	f, err := file.New(file.ID(uuid.NewString()), tid, file.PurposeSignature, []byte("pixels"), 3, 2, "s.png",
		file.Author{MembershipID: membership.ID(uuid.NewString())}, time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.NoError(t, files.Add(t.Context(), f))
	store := keyed{f.ObjectKey(): "pixels"}

	content, err := query.NewFileContentHandler(files, store).Handle(t.Context(), query.GetFileQuery{TenantID: tid, ID: f.ID()})
	require.NoError(t, err)
	got, err := io.ReadAll(content.Body)
	require.NoError(t, err)
	require.NoError(t, content.Body.Close())
	require.Equal(t, "pixels", string(got))
	require.Equal(t, int64(6), content.File.SizeBytes)

	info, err := query.NewFileInfoHandler(files).Handle(t.Context(), query.FileInfoQuery{TenantID: tid, ID: f.ID()})
	require.NoError(t, err)
	require.Equal(t, query.FileInfo{Purpose: "signature", Found: true}, info)

	other := tenant.ID(uuid.NewString())
	_, err = query.NewGetFileHandler(files).Handle(t.Context(), query.GetFileQuery{TenantID: other, ID: f.ID()})
	require.ErrorIs(t, err, file.ErrNotFound)
	info, err = query.NewFileInfoHandler(files).Handle(t.Context(), query.FileInfoQuery{TenantID: other, ID: f.ID()})
	require.NoError(t, err)
	require.False(t, info.Found)
}
