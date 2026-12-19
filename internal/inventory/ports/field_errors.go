package ports

import (
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// Rule codes carried in errors{field:[code]}. Wire-stable; the names follow the
// identity module's (`required`, `too_long`, `invalid_characters`, `invalid_type`).
const (
	ruleTooLong           = "too_long"
	ruleInvalidCharacters = "invalid_characters"
	ruleTooSmall          = "too_small"
	ruleTooLarge          = "too_large"
	ruleInvalidType       = "invalid_type"
	ruleInvalidFormat     = "invalid_format"
	ruleRequired          = "required"
	ruleInFuture          = "in_future"
)

// fieldErrors collects errors{field:[code]} for one request.
type fieldErrors map[string][]string

func (f fieldErrors) add(field, rule string) { f[field] = append(f[field], rule) }

// intRange records too_small / too_large for a sent value outside [min, max].
func (f fieldErrors) intRange(field string, v *int, lo, hi int) {
	switch {
	case v == nil:
	case *v < lo:
		f.add(field, ruleTooSmall)
	case *v > hi:
		f.add(field, ruleTooLarge)
	}
}

// text records invalid_characters / too_long for a sent value (trimmed, as the
// aggregate trims it) over max characters or holding the NUL character.
func (f fieldErrors) text(field string, v *string, maxChars int) {
	if v == nil {
		return
	}
	err := textlimit.Chars(field, strings.TrimSpace(*v), maxChars)
	switch {
	case errors.Is(err, textlimit.ErrInvalidCharacters):
		f.add(field, ruleInvalidCharacters)
	case errors.Is(err, textlimit.ErrTooLong):
		f.add(field, ruleTooLong)
	}
}

// productFieldErrors checks the product form's catalogue and alert fields
// against the aggregate's own bounds, so a refusal can name the field. A nil
// pointer is a field the request did not send. Returns nil when all pass.
func productFieldErrors(category *string, reorderLevel, thresholdDays *int) map[string][]string {
	errs := fieldErrors{}
	errs.text("product_category", category, product.ProductCategoryMaxLength)
	errs.intRange("reorder_level", reorderLevel, product.ReorderLevelMin, product.ReorderLevelMax)
	errs.intRange("expiry_alert_threshold_days", thresholdDays,
		product.ExpiryAlertThresholdDaysMin, product.ExpiryAlertThresholdDaysMax)
	if len(errs) == 0 {
		return nil
	}
	return errs
}

// productStockFilters checks the length of the product list's `category`, `dosage_form` and `manufacturer` values and reads
// `low_stock`, `quarantined` and `expiring_within_days` into filter. A value the server cannot
// read is refused by name, never ignored: a list that silently dropped
// `low_stock=yes` would show every product as if it were low on stock.
// Returns nil when all pass.
func productStockFilters(q url.Values, filter *query.ProductListFilter) map[string][]string {
	errs := fieldErrors{}

	for _, f := range []struct {
		name string
		max  int
	}{
		{"category", product.ProductCategoryMaxLength},
		{"dosage_form", product.DosageFormMaxLength},
		{"manufacturer", product.ManufacturerMaxLen},
	} {
		for _, v := range q[f.name] {
			value := strings.TrimSpace(v)
			errs.text(f.name, &value, f.max)
		}
	}

	switch q.Get("low_stock") {
	case "", "false":
	case "true":
		filter.LowStock = true
	default:
		errs.add("low_stock", ruleInvalidType)
	}

	switch q.Get("quarantined") {
	case "", "false":
	case "true":
		filter.Quarantined = true
	default:
		errs.add("quarantined", ruleInvalidType)
	}

	if raw := q.Get("expiring_within_days"); raw != "" {
		days, err := strconv.Atoi(raw)
		if err != nil {
			errs.add("expiring_within_days", ruleInvalidType)
		} else {
			errs.intRange("expiring_within_days", &days, 0, product.ExpiryAlertThresholdDaysMax)
			filter.ExpiringWithinDays = &days
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return errs
}
