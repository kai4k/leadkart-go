package command

import (
	"context"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// readHeld reads a retry's rows of kind through reader, by the kernel's rules (design 2026-12-12
// §4.2.3). A person's retry is all or nothing: a row that is missing, of another kind or import, closed,
// edited since or not the kind's row is refused ([bulkimport.ErrHeldRowNotFound] and its kin). A release
// (the cascade's rows, not one person's) leaves a row the person closed or edited since to them and lands
// the others; a row the inbox does not hold, or of another kind or import, fails it closed
// ([bulkimport.ErrReleasedRowAbsent]); a kind outside the release's own cascade is refused for good
// ([bulkimport.ErrReleaseOutsideCascade]).
func readHeld[R any](ctx context.Context, reader HeldRowReader, tid tenant.ID, kind bulkimport.Kind, retry *bulkimport.RetryOf, released bool) (bulkimport.HeldRows[R], error) { // arch-test:bare-any-generic — R is the kind's row DTO; it is only decoded.
	read := func(ctx context.Context, id uuid.UUID) (bulkimport.HeldRowView, error) {
		return reader.HeldRow(ctx, tid, id)
	}
	if released {
		return bulkimport.ReadReleasedRows[R](ctx, read, kind, retry.CascadeKinds, retry.Rows)
	}
	return bulkimport.ReadHeldRows[R](ctx, read, kind, retry.Rows)
}
