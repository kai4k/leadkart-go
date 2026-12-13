package command

import (
	"fmt"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// CodeSupplierKindCannotSupplyMedicine is the [LineError] code of a medicine line from a packing or
// other supplier: it delivers no medicine, so it is neither ordered nor received one.
const CodeSupplierKindCannotSupplyMedicine = "supplier_kind_cannot_supply_medicine"

// LineError refuses one line of a purchase document (an order, a goods receipt) on one of its members:
// Index is the line's position in the request or the order (0-based), Field the request member,
// Code why. The answer is 422 validation_failed with errors["lines[Index].Field"] = [Code].
type LineError struct {
	Index int
	Field string
	Code  string
}

func (e *LineError) Error() string {
	return fmt.Sprintf("purchase: lines[%d].%s: %s", e.Index, e.Field, e.Code)
}

// refuseMedicineFrom is the one rule of who supplies a medicine, for an order and a receipt alike: line i
// carrying a medicine from a supplier whose kind sells none ([supplier.Kind.SuppliesMedicine]) is a
// [*LineError] on its item_id. A licence gap does not stop an order; it stops receiving the goods.
func refuseMedicineFrom(sup *supplier.Supplier, i int, medicine bool) error {
	if medicine && !sup.Details().Kind.SuppliesMedicine() {
		return &LineError{Index: i, Field: "item_id", Code: CodeSupplierKindCannotSupplyMedicine}
	}
	return nil
}
