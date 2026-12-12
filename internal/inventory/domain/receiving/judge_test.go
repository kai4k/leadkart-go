package receiving_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
)

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func line() receiving.ReceiptLine {
	return receiving.ReceiptLine{
		LineNo: 1, ProductID: product.ID(ids.NewV7().String()), BatchNumber: "LOT-1",
		ManufactureDate: day(2026, 1, 1), ExpiryDate: day(2028, 1, 31),
		ManufacturerName: "Sun Remedies", ManufacturingLicenceNumber: "ML-77", MRPPaise: 12000, LandedRatePaise: 4000, Quantity: 10,
	}
}

func active() receiving.LineFacts {
	return receiving.LineFacts{ProductFound: true, ProductActive: true}
}

func existing(l receiving.ReceiptLine) receiving.LineFacts {
	f := active()
	f.Batch = &receiving.ExistingBatch{ExpiryDate: l.ExpiryDate, MRPPaise: l.MRPPaise, HasMRP: true}
	return f
}

func TestJudgeLine(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		facts    func(receiving.ReceiptLine) receiving.LineFacts
		edit     func(*receiving.ReceiptLine)
		wantErr  error
		wantCode stockrequest.Reason
		warnings []string
	}{
		"a new batch is accepted":           {facts: func(receiving.ReceiptLine) receiving.LineFacts { return active() }},
		"an existing batch is accepted":     {facts: existing},
		"a product that is not the company": {facts: func(receiving.ReceiptLine) receiving.LineFacts { return receiving.LineFacts{} }, wantErr: product.ErrNotFound, wantCode: stockrequest.ReasonProductNotFound},
		"an inactive product": {facts: func(receiving.ReceiptLine) receiving.LineFacts {
			return receiving.LineFacts{ProductFound: true}
		}, wantErr: product.ErrInactive, wantCode: stockrequest.ReasonProductInactive},
		"another MRP on an existing batch": {facts: existing, edit: func(l *receiving.ReceiptLine) { l.MRPPaise = 99999 },
			wantErr: receiving.ErrBatchMismatch, wantCode: stockrequest.ReasonBatchMismatch},
		"another expiry on an existing batch": {facts: existing, edit: func(l *receiving.ReceiptLine) { l.ExpiryDate = day(2029, 1, 31) },
			wantErr: receiving.ErrBatchMismatch, wantCode: stockrequest.ReasonBatchMismatch},
		"an existing batch without an MRP": {facts: func(l receiving.ReceiptLine) receiving.LineFacts {
			f := existing(l)
			f.Batch.HasMRP = false
			return f
		}, wantErr: receiving.ErrBatchMismatch, wantCode: stockrequest.ReasonBatchMismatch},
		"an existing batch past its printed expiry": {
			facts: func(l receiving.ReceiptLine) receiving.LineFacts {
				l.ExpiryDate = day(2025, 1, 31)
				return existing(l)
			},
			edit:    func(l *receiving.ReceiptLine) { l.ExpiryDate = day(2025, 1, 31) },
			wantErr: batch.ErrExpired, wantCode: stockrequest.ReasonBatchExpired},
		"a new batch past its printed expiry": {facts: func(receiving.ReceiptLine) receiving.LineFacts { return active() },
			edit:    func(l *receiving.ReceiptLine) { l.ExpiryDate = day(2025, 1, 31); l.ManufactureDate = day(2024, 1, 1) },
			wantErr: batch.ErrExpired, wantCode: stockrequest.ReasonBatchExpired},
		"a manufacture date in the future": {facts: func(receiving.ReceiptLine) receiving.LineFacts { return active() },
			edit:    func(l *receiving.ReceiptLine) { l.ManufactureDate = now.AddDate(0, 1, 0) },
			wantErr: batch.ErrManufactureDateInFuture, wantCode: stockrequest.ReasonInvalidBatch},
		"a quantity of zero": {facts: func(receiving.ReceiptLine) receiving.LineFacts { return active() },
			edit: func(l *receiving.ReceiptLine) { l.Quantity = 0 }, wantErr: batch.ErrInvalid, wantCode: stockrequest.ReasonInvalidBatch},
		"stock past the sellable cut-off warns": {facts: func(receiving.ReceiptLine) receiving.LineFacts { return active() },
			edit:     func(l *receiving.ReceiptLine) { l.ExpiryDate = day(2027, 2, 28) },
			warnings: []string{receiving.WarningPastSellableCutoff}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := line()
			facts := c.facts(l)
			if c.edit != nil {
				c.edit(&l)
			}
			warnings, err := receiving.JudgeLine(facts, l, window())
			if c.wantErr == nil {
				require.NoError(t, err)
				require.Equal(t, c.warnings, warnings)
				return
			}
			require.ErrorIs(t, err, c.wantErr)
			code, _, _, ok := receiving.Refusal(err)
			require.True(t, ok)
			require.Equal(t, c.wantCode, code)
		})
	}
}

func TestJudgeLine_TheMakerOfANewBatchIsNamed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		edit        func(*receiving.ReceiptLine)
		manufacture string
		want        receiving.MakerError
	}{
		"no licence":              {edit: func(l *receiving.ReceiptLine) { l.ManufacturingLicenceNumber = "" }, want: receiving.MakerError{Field: "manufacturing_licence_number", Code: "required"}},
		"no name, no default":     {edit: func(l *receiving.ReceiptLine) { l.ManufacturerName = "" }, want: receiving.MakerError{Field: "manufacturer_name", Code: "required"}},
		"a name that is too long": {edit: func(l *receiving.ReceiptLine) { l.ManufacturerName = strings.Repeat("m", 201) }, want: receiving.MakerError{Field: "manufacturer_name", Code: "too_long"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := line()
			c.edit(&l)
			_, err := receiving.JudgeLine(active(), l, window())
			got, ok := errors.AsType[*receiving.MakerError](err)
			require.True(t, ok, "%v", err)
			require.Equal(t, c.want, *got)
			code, field, fieldCode, ok := receiving.Refusal(err)
			require.True(t, ok)
			require.Equal(t, stockrequest.ReasonInvalidBatch, code)
			require.Equal(t, c.want.Field, field)
			require.Equal(t, c.want.Code, fieldCode)
		})
	}
}

func TestJudgeLine_ANewBatchTakesTheProductsManufacturerWhenTheReceiptNamesNone(t *testing.T) {
	t.Parallel()
	l := line()
	l.ManufacturerName = ""
	f := active()
	f.ProductManufacturer = "Cipla Ltd"
	_, err := receiving.JudgeLine(f, l, window())
	require.NoError(t, err)
}

func TestJudgeLine_AnExistingBatchNeedsNoMaker(t *testing.T) {
	t.Parallel()
	l := line()
	f := existing(l)
	l.ManufacturerName, l.ManufacturingLicenceNumber = "", ""
	_, err := receiving.JudgeLine(f, l, window())
	require.NoError(t, err)
}

func TestRefusal_AFaultIsNotARefusal(t *testing.T) {
	t.Parallel()
	_, _, _, ok := receiving.Refusal(errors.New("connection reset"))
	require.False(t, ok)
	_, _, _, ok = receiving.Refusal(batch.ErrBatchNumberTaken)
	require.False(t, ok, "a batch made at the same moment is retried, never refused")
}

func TestJudgeLines_AnswersEveryLineAndFollowsABatchAnEarlierLineMakes(t *testing.T) {
	t.Parallel()
	first, second, other := line(), line(), line()
	second.LineNo, second.ProductID = 2, first.ProductID // the same new batch again
	other.LineNo = 3
	clash := line()
	clash.LineNo, clash.ProductID = 4, first.ProductID
	clash.MRPPaise = 99999 // the batch line 1 makes, with another MRP
	facts := []receiving.LineFacts{active(), active(), {}, active()}

	got := receiving.JudgeLines(facts, []receiving.ReceiptLine{first, second, other, clash}, window())

	require.Len(t, got, 4)
	require.NoError(t, got[0].Err)
	require.NoError(t, got[1].Err, "a later line adds to the batch the earlier one makes")
	require.Equal(t, stockrequest.ReasonProductNotFound, got[2].Code)
	require.Equal(t, stockrequest.ReasonBatchMismatch, got[3].Code)
	for i, v := range got {
		require.Equal(t, i+1, v.LineNo)
	}
}

func TestFactsOf_IsWhatTheLineIsJudgedAgainst(t *testing.T) {
	t.Parallel()
	tid, actor := tenant.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String())
	p, err := product.New(product.ID(ids.NewV7().String()), tid, actor, product.Spec{SKU: "FO-1", Name: "Drug", DosageForm: "Tablet",
		PackSize: "10", HSNCode: "3004", GSTRateBps: 500, Manufacturer: "Cipla Ltd"}, now)
	require.NoError(t, err)
	b, err := batch.New(batch.ID(ids.NewV7().String()), p.ID(), tid, actor, batch.Spec{BatchNumber: "LOT-1", ExpiryDate: day(2028, 1, 31),
		ManufacturerName: "Cipla", ManufacturingLicenceNumber: "ML-1", MRPPaise: 9900, PurchasePricePaise: 5000}, now)
	require.NoError(t, err)

	require.Equal(t, receiving.LineFacts{}, receiving.FactsOf(nil, nil), "no product: nothing is found")
	require.Equal(t, receiving.LineFacts{ProductFound: true, ProductActive: true, ProductManufacturer: "Cipla Ltd"}, receiving.FactsOf(p, nil))
	require.Equal(t, receiving.LineFacts{ProductFound: true, ProductActive: true, ProductManufacturer: "Cipla Ltd",
		Batch: &receiving.ExistingBatch{ExpiryDate: day(2028, 1, 31), MRPPaise: 9900, HasMRP: true}}, receiving.FactsOf(p, b))
}
