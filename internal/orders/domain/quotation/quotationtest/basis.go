package quotationtest

import "github.com/leadkart/leadkart-go/internal/orders/domain/quotation"

// Within is the tax basis of a sale within [HomeState] (CGST + SGST), with no round-off: the basis a
// test uses when the place of supply is not what it is about.
var Within = quotation.TaxBasis{CompanyState: HomeState, PlaceOfSupply: HomeState} //nolint:gochecknoglobals // a test fixture value, never written
