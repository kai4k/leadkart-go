package command

import (
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// missingExpiry is the answer of an action that would reserve or sell units of a batch without an
// expiry (an imported batch): the one missing_field problem, naming the batch to fill.
func missingExpiry(b *batch.Batch) *completeness.MissingError {
	return &completeness.MissingError{
		Kind: completeness.KindBatch, RecordID: b.ID().String(), RecordName: b.BatchNumber(),
		Field: batch.FieldExpiryDate, Action: completeness.ActionSelling,
	}
}

// missingOnBatch is the gap that keeps a batch out of FEFO: its expiry (selling) when it has none,
// else its MRP (the invoice prints and checks it, preflight M12).
func missingOnBatch(b *batch.Batch) *completeness.MissingError {
	if !b.HasExpiry() {
		return missingExpiry(b)
	}
	return &completeness.MissingError{
		Kind: completeness.KindBatch, RecordID: b.ID().String(), RecordName: b.BatchNumber(),
		Field: batch.FieldMRP, Action: completeness.ActionInvoicing,
	}
}

// namedExpiryGap turns the batch's [batch.ErrExpiryMissing] into [missingExpiry] (the batch named);
// any other error is returned as it is.
func namedExpiryGap(b *batch.Batch, err error) error {
	if errors.Is(err, batch.ErrExpiryMissing) {
		return missingExpiry(b)
	}
	return err
}
