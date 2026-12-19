package command

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file/filetest"
)

type noStore struct{}

func (noStore) Put(context.Context, string, []byte, string) error { return nil }

func TestUploadFile_WaitsForADecodeSlot(t *testing.T) {
	t.Parallel()
	h := NewUploadFileHandler(filetest.NewFakeRepository(), noStore{}, time.Now, func() file.ID { return "f" })
	for range cap(h.decodes) {
		h.decodes <- struct{}{}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := h.Handle(ctx, UploadFileCommand{TenantID: "t", Purpose: file.PurposeSignature, Raw: []byte("x")})

	require.ErrorIs(t, err, context.Canceled, "no picture is decoded while every slot is taken")
}
