package bill

import (
	"errors"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// ErrNotHeld — only a bill held for a rate variance is entered again (409).
var ErrNotHeld = errors.New("bill: only a held bill can be edited")

// ErrStale — the bill changed since the caller read it (409).
var ErrStale = errors.New("bill: the bill changed since it was read")

// Revise enters a held bill again: its header and prices, over the same receipt lines and quantities. The id,
// number and supplier stay. Nobody who ever revised it can release it.
func (b *Bill) Revise(in NewInput) error {
	if b.status == StatusCancelled {
		return ErrCancelled
	}
	if b.review != ReviewNeedsReview {
		return ErrNotHeld
	}
	if !slices.EqualFunc(b.lines, in.Lines, func(l Line, n LineInput) bool {
		return l.GRNID == n.GRNID && l.GRNLineNo == n.GRNLineNo && l.Qty == n.Qty
	}) {
		return fmt.Errorf("%w: a held bill keeps its receipt lines and quantities", ErrInvalid)
	}
	in.ID, in.TenantID, in.NumberSeq, in.SupplierID = b.id, b.tenantID, b.numberSeq, b.supplierID
	next, err := New(in)
	if err != nil {
		return err
	}
	next.createdAt, next.createdBy, next.version, next.events = b.createdAt, b.createdBy, b.version, b.events
	next.revisedBy = b.revisedBy
	if !slices.Contains(next.revisedBy, in.Actor) {
		next.revisedBy = append(slices.Clone(next.revisedBy), in.Actor)
	}
	next.touch(in.Now)
	next.recordEvent(Revised{BillID: next.id, TenantID: next.tenantID, SupplierID: next.supplierID, At: next.updatedAt})
	*b = *next
	return nil
}

// RevisedBy is everyone who entered the held bill again, each once, in the order of their first edit.
func (b *Bill) RevisedBy() []memberid.ID { return slices.Clone(b.revisedBy) }
