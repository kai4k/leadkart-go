package query

import "github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"

// OrderNumberSearch reads a typed order number (SO-0042, 42) as the list's NumberSeq.
func OrderNumberSearch(text string) (int64, bool) {
	return documentnumber.Parse(documentnumber.KindSalesOrder, text)
}

// QuotationNumberSearch is [OrderNumberSearch] for a quotation number.
func QuotationNumberSearch(text string) (int64, bool) {
	return documentnumber.Parse(documentnumber.KindQuotation, text)
}
