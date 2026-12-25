package command_test

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file/filetest"
)

func upload(t *testing.T) command.UploadFileCommand {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 10, 6))))
	return command.UploadFileCommand{
		TenantID: tenancy.ID(uuid.NewString()), Purpose: file.PurposeLetterheadLogo, Raw: b.Bytes(), OriginalName: "logo.png",
		Author: file.Author{MembershipID: memberid.ID(uuid.NewString())},
	}
}

func TestUploadFile_KeepsTheReEncodedPicture(t *testing.T) {
	t.Parallel()
	files := filetest.NewFakeRepository()
	h := command.NewUploadFileHandler(files, time.Now, func() file.ID { return file.ID(uuid.NewString()) })
	cmd := upload(t)

	id, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	got, err := files.GetContent(t.Context(), cmd.TenantID, id)
	require.NoError(t, err)
	_, err = png.Decode(bytes.NewReader(got))
	require.NoError(t, err)

	files.AddErr = errors.New("db down")
	_, err = h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, files.AddErr)
}

func TestUploadFile_RefusesWithoutStoring(t *testing.T) {
	t.Parallel()
	files := filetest.NewFakeRepository()
	h := command.NewUploadFileHandler(files, time.Now, func() file.ID { return file.ID(uuid.NewString()) })
	cmd := upload(t)
	cmd.Raw = []byte("GIF89a")
	_, err := h.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, file.ErrUnsupportedType)
	require.Zero(t, files.Count(cmd.TenantID))
}
