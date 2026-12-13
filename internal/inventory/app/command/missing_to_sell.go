package command

import (
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// missingToSell is the answer of an action that would reserve or sell units of a batch the import
// left without its number or its expiry: the one missing_field problem, naming the batch to fill
// (the number first, the field the batch is known by). nil when the batch has both.
func missingToSell(b *batch.Batch) *completeness.MissingError {
	switch {
	case !b.HasBatchNumber():
		return missingOn(b, batch.FieldBatchNumber, completeness.ActionSelling)
	case !b.HasExpiry():
		return missingOn(b, batch.FieldExpiryDate, completeness.ActionSelling)
	}
	return nil
}

// missingOnBatch is the gap that keeps a batch out of FEFO: its number or its expiry (selling) when
// it has none, else its MRP (the invoice prints and checks it, preflight M12).
func missingOnBatch(b *batch.Batch) *completeness.MissingError {
	if gap := missingToSell(b); gap != nil {
		return gap
	}
	return missingOn(b, batch.FieldMRP, completeness.ActionInvoicing)
}

func missingOn(b *batch.Batch, field string, action completeness.Action) *completeness.MissingError {
	return &completeness.MissingError{
		Kind: completeness.KindBatch, RecordID: b.ID().String(), RecordName: b.Name(),
		Field: field, Action: action,
	}
}

// namedSaleGap turns the batch's [batch.ErrBatchNumberMissing] or [batch.ErrExpiryMissing] into
// [missingToSell] (the batch named); any other error is returned as it is.
func namedSaleGap(b *batch.Batch, err error) error {
	if errors.Is(err, batch.ErrBatchNumberMissing) || errors.Is(err, batch.ErrExpiryMissing) {
		if gap := missingToSell(b); gap != nil {
			return gap
		}
	}
	return err
}
