package command_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file/filetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type puts struct {
	err  error
	keys []string
}

func (p *puts) Put(_ context.Context, key string, _ []byte, _ string) error {
	if p.err != nil {
		return p.err
	}
	p.keys = append(p.keys, key)
	return nil
}

func upload(t *testing.T) command.UploadFileCommand {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 10, 6))))
	return command.UploadFileCommand{
		TenantID: tenant.ID(uuid.NewString()), Purpose: file.PurposeLetterheadLogo, Raw: b.Bytes(), OriginalName: "logo.png",
		Author: file.Author{MembershipID: membership.ID(uuid.NewString())},
	}
}

func TestUploadFile_PutsBeforeItRecords(t *testing.T) {
	t.Parallel()
	down := errors.New("store down")
	files := filetest.NewFakeRepository()
	store := &puts{err: down}
	h := command.NewUploadFileHandler(files, store, time.Now, func() file.ID { return file.ID(uuid.NewString()) })
	cmd := upload(t)

	_, err := h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, down)
	require.Zero(t, files.Count(cmd.TenantID), "nothing is recorded for bytes that were not stored")

	store.err = nil
	id, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	got, err := files.GetByID(t.Context(), cmd.TenantID, id)
	require.NoError(t, err)
	require.Equal(t, []string{got.ObjectKey()}, store.keys)

	// a record that fails leaves the object: the store never deletes
	files.AddErr = errors.New("db down")
	_, err = h.Handle(t.Context(), cmd)
	require.Error(t, err)
	require.Len(t, store.keys, 2)
}

func TestUploadFile_RefusesWithoutStoring(t *testing.T) {
	t.Parallel()
	store := &puts{}
	h := command.NewUploadFileHandler(filetest.NewFakeRepository(), store, time.Now, func() file.ID { return file.ID(uuid.NewString()) })
	cmd := upload(t)
	cmd.Raw = []byte("GIF89a")
	_, err := h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, file.ErrUnsupportedType)
	require.Empty(t, store.keys)
}
