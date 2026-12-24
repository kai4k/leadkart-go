package ports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication/creditapplicationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt/receipttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// claimsVerifier answers every token with the claims given: the routes' own permission gates are under test.
type claimsVerifier struct{ c *jwt.Claims }

func (v claimsVerifier) Verify(string) (*jwt.Claims, error) { return v.c, nil }

type freshStamps struct{}

func (freshStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

// routedAs serves one request through the module's routes for a caller holding perms (Bearer token, verified as those
// claims), with the app given.
func routedAs(t *testing.T, a app.Application, tid tenancy.ID, perms []string, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	AddRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), a, claimsVerifier{&jwt.Claims{RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()}, SecurityStamp: "s", FamilyID: uuid.NewString(),
		MembershipID: uuid.NewString(), TenantID: tid.String(), TenantSlug: "acme", Permissions: perms}}, freshStamps{}, nil, nil)
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer x")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	return rec
}

// Task 13: every receipt, application and advance-refund write needs orders.payments.record and every receipt read
// orders.payments.read (403 before the handler runs, so the empty app is never reached).
func TestOrdersHTTP_ReceiptRoutesNeedPaymentsRecord(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Orders
	id := uuid.NewString()
	writes := []string{
		"/api/v1/orders/receipts",
		"/api/v1/orders/receipts/" + id + "/cancellations",
		"/api/v1/orders/receipts/" + id + "/refunds",
		"/api/v1/orders/advance-refunds/" + id + "/reversals",
		"/api/v1/orders/credit-applications",
		"/api/v1/orders/credit-applications/" + id + "/reversals",
	}
	for _, path := range writes {
		rec := routedAs(t, app.Application{}, tenancy.ID(uuid.NewString()), []string{p.Payments.Read, p.Orders.Read, p.Orders.ReadAll}, http.MethodPost, path, `{}`)
		require.Equal(t, http.StatusForbidden, rec.Code, "POST %s without payments.record: %s", path, rec.Body)
	}
	for _, path := range []string{"/api/v1/orders/receipts", "/api/v1/orders/receipts/" + id} {
		rec := routedAs(t, app.Application{}, tenancy.ID(uuid.NewString()), []string{p.Orders.Read, p.Quotations.Read}, http.MethodGet, path, "")
		require.Equal(t, http.StatusForbidden, rec.Code, "GET %s without payments.read: %s", path, rec.Body)
	}
}

// approvedOrderApp is an app whose orders hold one quotation_approved order, served to a whole-company caller: the
// payments route (refunds only) and the receipts route reach their commands.
func approvedOrderApp(t *testing.T) (app.Application, tenancy.ID, order.ID) {
	t.Helper()
	tid := tenancy.ID(uuid.NewString())
	orders := ordertest.NewFakeRepository()
	o, err := order.New(order.NewInput{NumberSeq: 1, ID: order.ID(uuid.NewString()), TenantID: tid, ApprovedQuotationID: quotation.ID(uuid.NewString()),
		CustomerLeadID: quotation.CustomerLeadID(uuid.NewString()), ConfirmedItems: []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S",
			Quantity: 1, UnitMrpPaise: 1_000, ListRatePaise: 1_000, UnitSalePaise: 1_000, HSN: "30049099"}},
		CreatedByMembershipID: memberid.ID(uuid.NewString()), Now: testNow(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.NoError(t, orders.Add(t.Context(), o))
	now := testNow
	a := app.Application{Leads: knownLeadSource{}, LeadTeam: noTeam{},
		Commands: app.Commands{
			RecordPayment: command.NewRecordPaymentHandler(inlineUoW{}, refusingMoney{}, orders, paymenttest.NewFakeRepository(), noOrderMoney{}, now, terms330{},
				func() payment.ID { return payment.ID(uuid.NewString()) }),
			RecordReceipt: command.NewRecordReceiptHandler(inlineUoW{}, refusingMoney{}, orders, receipttest.NewFakeRepository(),
				creditapplicationtest.NewFakeRepository(), noBalances{}, documentnumbertest.NewFakeAllocator(), terms330{}, now,
				func() receipt.ID { return receipt.ID(uuid.NewString()) }, func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }),
		},
		Queries: app.Queries{GetOrder: query.NewGetOrderHandler(orders, unusedLeadSource{})},
	}
	return a, tid, o.ID()
}

// wholeCompany is a caller who records and reads payments and sees every order (a write still reads the customer it
// names: one not there is 404).
func wholeCompany() []string {
	p := permission.IdentityPermissions.Orders
	return []string{p.Payments.Record, p.Payments.Read, p.Orders.Read, p.Orders.ReadAll}
}

// Task 13: the hand token route is gone (no route), and the payments route records refunds only: a hand full payment
// is 422 validation_failed, nothing written.
func TestOrdersHTTP_RetiredRoutesAreGone(t *testing.T) {
	t.Parallel()
	a, tid, orderID := approvedOrderApp(t)
	rec := routedAs(t, a, tid, wholeCompany(), http.MethodPost, "/api/v1/orders/orders/"+orderID.String()+"/token-payment",
		`{"method":"upi","amount_paise":100}`)
	require.Contains(t, []int{http.StatusNotFound, http.StatusMethodNotAllowed}, rec.Code, "the token route: %s", rec.Body)

	rec = routedAs(t, a, tid, wholeCompany(), http.MethodPost, "/api/v1/orders/orders/"+orderID.String()+"/payments",
		`{"kind":"full","method":"upi","amount_paise":100}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, "%s", rec.Body)
	require.Contains(t, rec.Body.String(), `"validation_failed"`)
}

// Task 13: only the cancel settlement writes an order_transfer receipt; the receipts route refuses the method on its
// field (422 validation_failed, errors.method = [not_allowed]).
func TestOrdersHTTP_ReceiptRouteRefusesOrderTransfer(t *testing.T) {
	t.Parallel()
	a, tid, _ := approvedOrderApp(t)
	body := fmt.Sprintf(`{"customer_lead_id":%q,"amount_paise":1000,"method":"order_transfer","received_on":"2026-12-01"}`, uuid.NewString())
	rec := routedAs(t, a, tid, wholeCompany(), http.MethodPost, "/api/v1/orders/receipts", body)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, "%s", rec.Body)
	var got struct {
		Error  string              `json:"error"`
		Errors map[string][]string `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "validation_failed", got.Error)
	require.Equal(t, map[string][]string{"method": {"not_allowed"}}, got.Errors)
}

// Task 13: every typed refusal a credit write can return answers its own status and code, never 500 (the list is the
// commands' documented refusals: tasks 6, 7, 9, 10, 11 and the settlement vocabulary).
func TestMapCreditWrite_EveryRefusalIsTyped(t *testing.T) {
	t.Parallel()
	wrap := func(err error) error { return fmt.Errorf("orders x: %w", err) }
	line := func(i int, field string, err error) error {
		return &settlement.LineError{Index: i, Field: field, Err: err}
	}
	cases := []struct {
		name   string
		err    error
		status int
		code   string
		field  string // the errors key, "" when the body has none
	}{
		{"receipt not found", receipt.ErrNotFound, 404, "receipt_not_found", ""},
		{"advance refund not found", advancerefund.ErrNotFound, 404, "advance_refund_not_found", ""},
		{"order not found", order.ErrNotFound, 404, "order_not_found", ""},
		{"credit application not found", creditapplication.ErrNotFound, 404, "credit_application_not_found", ""},
		{"refund not permitted", command.ErrRefundNotPermitted, 403, "permission_required", ""},
		{"duplicate reference", receipt.ErrDuplicateReference, 409, "payment_duplicate_reference", ""},
		{"refund reference taken", payment.ErrAlreadyExistsForExternalReference, 409, "payment_duplicate_reference", ""},
		{"already cancelled", receipt.ErrAlreadyCancelled, 409, settlement.CodeAlreadyCancelled, ""},
		{"token pending", receipt.ErrEarmarkPending, 409, "receipt_token_pending", ""},
		{"refunded", receipt.ErrRefunded, 409, "receipt_refunded", ""},
		{"transfer not returned", receipt.ErrTransferNotReturned, 409, "order_transfer_not_returned", ""},
		{"not awaiting token", order.ErrNotAwaitingToken, 409, "order_not_awaiting_token", ""},
		{"order cancelled", order.ErrCancelled, 409, "order_not_awaiting_token", ""},
		{"order choice", command.ErrOrderChoiceNotAllowed, 409, "order_choice_not_allowed", ""},
		{"receivable opening", receivable.ErrOpening, 409, "receivable_opening", ""},
		{"exceeds credit", creditapplication.ErrExceedsCredit, 409, settlement.CodeExceedsCredit, ""},
		{"exceeds outstanding", creditapplication.ErrExceedsOutstanding, 409, settlement.CodeExceedsOutstanding, ""},
		{"target not open", creditapplication.ErrTargetNotOpen, 409, settlement.CodeTargetNotOpen, ""},
		{"order settling", creditapplication.ErrOrderSettling, 409, "order_settling", ""},
		{"source not credit", creditapplication.ErrSourceNotCredit, 409, settlement.CodeSourceNotCredit, ""},
		{"already reversed", creditapplication.ErrAlreadyReversed, 409, settlement.CodeAlreadyReversed, ""},
		{"refund already reversed", advancerefund.ErrAlreadyReversed, 409, settlement.CodeAlreadyReversed, ""},
		{"not reversible", creditapplication.ErrNotReversible, 409, settlement.CodeReversalNotReversible, ""},
		{"refund not reversible", advancerefund.ErrNotReversible, 409, settlement.CodeReversalNotReversible, ""},
		{"not same party", creditapplication.ErrNotSameParty, 422, settlement.CodeNotSameParty, ""},
		{"applied before document", creditapplication.ErrAppliedBeforeDocument, 422, settlement.CodeAppliedBeforeDocument, ""},
		{"cheque by hand", receipt.ErrChequeUseRegister, 422, "cheque_payment_use_register", ""},
		{"transfer by hand", receipt.ErrTransferBySettlementOnly, 422, "validation_failed", "method"},
		{"earmarked with applications", receipt.ErrEarmarkTakesNoApplications, 422, "validation_failed", "applications"},
		{"after the business day", command.ErrFutureDate, 422, "date_in_future", "received_on"},
		{"a field", &command.FieldError{Field: "order", Reason: "required", Err: command.ErrOrderChoice}, 422, "validation_failed", "order"},
		{"refund before money", &command.FieldError{Field: "refund.refunded_on", Reason: "before_money", Err: command.ErrRefundBeforeMoney}, 422,
			"validation_failed", "refund.refunded_on"},
		{"cheques in hand", &order.ChequesInHandError{Cheques: []order.ChequeRef{{ID: "c1", Number: "000001", AmountPaise: 1, Status: "in_hand"}}}, 409,
			"order_has_cheques_in_hand", ""},
		{"a line's target is not there", line(2, "target_id", creditapplication.ErrNotFound), 404, "credit_target_not_found", "applications[2].target_id"},
		{"a line over what is owed", line(0, "amount_paise", creditapplication.ErrExceedsOutstanding), 409, settlement.CodeExceedsOutstanding,
			"applications[0].amount_paise"},
		{"a line on an opening receivable", line(1, "target_id", receivable.ErrOpening), 409, "receivable_opening", "applications[1].target_id"},
		{"a line of another customer", line(0, "target_id", creditapplication.ErrNotSameParty), 422, settlement.CodeNotSameParty,
			"applications[0].target_id"},
		{"a text past its limit", fmt.Errorf("%w: %w", receipt.ErrInvalid, &textlimit.Error{Field: "reference", Max: 100, Unit: textlimit.UnitChars}), 422,
			"reference_too_long", ""},
		{"a field of the input", fieldcheck.Positive(receipt.ErrInvalid, "amount_paise", 0), 422, "validation_failed", "amount_paise"},
		{"a reason left blank", textOnly(fieldcheck.Text(advancerefund.ErrInvalid, "reason", " ", 10, false)), 422, "validation_failed", "reason"},
		{"a receipt's input", receipt.ErrInvalid, 422, "validation_failed", ""},
		{"an application's input", creditapplication.ErrInvalid, 422, "validation_failed", ""},
		{"a refund's input", advancerefund.ErrInvalid, 422, "validation_failed", ""},
		{"an order's input", order.ErrInvalid, 422, "validation_failed", ""},
		{"a payment's input", payment.ErrInvalid, 422, "validation_failed", ""},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
		mapCreditWrite(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), req,
			creditWrite{op: "x", notFound: errCodeCreditApplicationNotFound, date: "received_on"}, wrap(tc.err))
		require.Equal(t, tc.status, rec.Code, "%s: %s", tc.name, rec.Body)
		var body struct {
			Error  string              `json:"error"`
			Errors map[string][]string `json:"errors"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), tc.name)
		require.Equal(t, tc.code, body.Error, tc.name)
		if tc.field != "" {
			require.Contains(t, body.Errors, tc.field, tc.name)
		}
	}
	// only an untyped fault is a 500
	rec := httptest.NewRecorder()
	mapCreditWrite(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil),
		creditWrite{op: "x"}, errors.New("the database is down"))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
}

// A table refusal answers a fixed detail: whatever the chain wraps (a layer's prefix, a driver's text) stays out of the
// body, and a duplicate receipt reference marks its field.
func TestMapCreditWrite_DetailIsFixed(t *testing.T) {
	t.Parallel()
	const internalText = `duplicate key value violates unique constraint "uq_orders_receipts_reference" (SQLSTATE 23505)`
	wrap := func(err error) error {
		return fmt.Errorf("orders repo: insert receipt: %w: %w", err, errors.New(internalText))
	}
	answer := func(err error) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mapCreditWrite(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil),
			creditWrite{op: "x", notFound: errCodeCreditApplicationNotFound, date: "received_on"}, err)
		return rec
	}
	refused := []error{receipt.ErrInvalid, creditapplication.ErrInvalid, advancerefund.ErrInvalid, order.ErrInvalid, payment.ErrInvalid,
		&settlement.LineError{Index: 0, Field: "amount_paise", Err: creditapplication.ErrExceedsOutstanding}}
	for _, f := range creditRefusals {
		refused = append(refused, f.target)
	}
	for _, err := range refused {
		body := answer(wrap(err)).Body.String()
		require.NotContains(t, body, "SQLSTATE", "%v", err)
		require.NotContains(t, body, "orders repo", "%v", err)
	}

	var got struct {
		Detail string              `json:"detail"`
		Errors map[string][]string `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(answer(wrap(receipt.ErrDuplicateReference)).Body.Bytes(), &got))
	require.Equal(t, "a receipt with this reference is already recorded", got.Detail)
	require.Equal(t, map[string][]string{"reference": {"duplicate"}}, got.Errors)
}

// refusingMoney is a money lock no test above reaches: the refusals under test come before any lock.
type refusingMoney struct{}

func (refusingMoney) LockMoney(context.Context, tenancy.ID, string) error {
	return errors.New("unexpected money lock")
}

func (refusingMoney) LockMoneyOfMany(context.Context, tenancy.ID, []string) error {
	return errors.New("unexpected money lock")
}

// noBalances reads nothing: the refusals under test come before any balance read.
type noBalances struct{}

func (noBalances) Balances(context.Context, tenancy.ID, int, []creditapplication.DocRef) (map[creditapplication.DocRef]creditapplication.Balance, error) {
	return nil, errors.New("unexpected balances read")
}

// noOrderMoney reads nothing: the refusals under test come before any money read.
type noOrderMoney struct{}

func (noOrderMoney) GetOrderMoneyFacts(context.Context, tenancy.ID, string, string) (order.MoneyFacts, error) {
	return order.MoneyFacts{}, errors.New("unexpected money read")
}

func (noOrderMoney) ListChequesInHandForOrder(context.Context, tenancy.ID, string) ([]order.ChequeRef, error) {
	return nil, errors.New("unexpected cheques read")
}

func (noOrderMoney) PaymentReferenceTaken(context.Context, tenancy.ID, string) (bool, error) {
	return false, errors.New("unexpected reference read")
}

func (noOrderMoney) ChequeReturnedSincePaise(context.Context, tenancy.ID, string, time.Time) (int64, error) {
	return 0, errors.New("unexpected returns read")
}

// terms330 is a company on 30-day terms whose business day runs at UTC+05:30.
type terms330 struct{}

func (terms330) InvoiceTerms(context.Context, tenancy.ID) (int, int, error) { return 30, 330, nil }
func (terms330) AdvanceRules(context.Context, tenancy.ID) (commercepolicy.Payment, error) {
	return commercepolicy.Payment{}, nil
}

// testNow is the fixed instant of these tests, before the receipts' dates (2026-12-01 is on or before its business day).
func testNow() time.Time { return time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) }

// Final contract review I1: a customer that is not there is 404 lead_not_found on both credit writes for a caller who
// sees the whole company too (the scope alone never answers "visible" for a lead it has not read); the command never
// runs (it is not wired here: reaching it would be a 500).
func TestOrdersHTTP_CreditWritesRefuseAnUnknownCustomerForTheWholeCompany(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(uuid.NewString())
	a := app.Application{Leads: oneLead{id: uuid.NewString()}, LeadTeam: noTeam{}}
	unknown := uuid.NewString()
	for path, body := range map[string]string{
		"/api/v1/orders/receipts": fmt.Sprintf(`{"customer_lead_id":%q,"amount_paise":1000,"method":"upi","received_on":"2026-12-01"}`, unknown),
		"/api/v1/orders/credit-applications": fmt.Sprintf(`{"party_id":%q,"source_kind":"receipt","source_id":%q,"applied_on":"2026-12-01",
			"applications":[{"target_kind":"opening","target_id":%q,"amount_paise":100}]}`, unknown, uuid.NewString(), uuid.NewString()),
		"/api/v1/orders/cheques": fmt.Sprintf(`{"customer_lead_id":%q,"number":"000123","drawee_bank":"HDFC Bank","drawer_name":"A","amount_paise":1000,
			"cheque_date":"2026-12-01","received_on":"2026-12-01"}`, unknown),
		"/api/v1/orders/cheque-series": fmt.Sprintf(`{"customer_lead_id":%q,"drawee_bank":"HDFC Bank","drawer_name":"A","received_on":"2026-12-01",
			"cheques":[{"number":"000124","cheque_date":"2026-12-01","amount_paise":1000}]}`, unknown),
	} {
		rec := routedAs(t, a, tid, wholeCompany(), http.MethodPost, path, body)
		require.Equal(t, http.StatusNotFound, rec.Code, "POST %s: %s", path, rec.Body)
		var got struct {
			Error string `json:"error"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Equal(t, "lead_not_found", got.Error, "POST %s", path)
	}
}

// Final review contract Minor 1: one rule for a malformed id on the credit routes, purchase's: the receipts list's
// filters and the reversal paths answer 400 invalid_id (httpanswer.QueryID's code) before anything is read.
func TestOrdersHTTP_MalformedIDsAnswerInvalidID(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/orders/receipts?customer_lead_id=nope"},
		{http.MethodGet, "/api/v1/orders/receipts?order_id=nope"},
		{http.MethodPost, "/api/v1/orders/credit-applications/nope/reversals"},
		{http.MethodPost, "/api/v1/orders/advance-refunds/nope/reversals"},
		{http.MethodGet, "/api/v1/orders/receipts/nope"},
		{http.MethodPost, "/api/v1/orders/receipts/nope/cancellations"},
		{http.MethodPost, "/api/v1/orders/receipts/nope/refunds"},
		{http.MethodGet, "/api/v1/orders/customers/nope/credits"},
	} {
		rec := routedAs(t, app.Application{}, tenancy.ID(uuid.NewString()), wholeCompany(), c.method, c.path, `{"reason":"wrong bill"}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, "%s %s: %s", c.method, c.path, rec.Body)
		var got struct {
			Error string `json:"error"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Equal(t, "invalid_id", got.Error, "%s %s", c.method, c.path)
	}
}

func textOnly(_ string, err error) error { return err }

// AC3b item 3: a receipt recorded by LeadKart support says so and names no membership (support recorded it: the receipt holds no membership author at all);
// a member's names theirs.
func TestReceiptToDto_CreatedBySupport(t *testing.T) {
	t.Parallel()
	member := receiptToDto(query.ReceiptView{CreatedByMembershipID: "m-1"})
	require.False(t, member.CreatedBySupport)
	require.Equal(t, "m-1", member.CreatedByMembershipID)
	staff := receiptToDto(query.ReceiptView{CreatedByOperatorPersonID: "p-1"})
	require.True(t, staff.CreatedBySupport)
	require.Empty(t, staff.CreatedByMembershipID)
}

// Final review contract Minor 4: one rule on the wire for "LeadKart staff did it", CreditApplicationDto's: a boolean
// *_by_support, the operator's person never named to the company. An invoice issued and a receipt cancelled inside the
// operator scope answer issued_by_support / cancelled_by_support true and no person id; a member's answer false.
func TestSupportAuthor_IsABooleanNeverThePerson(t *testing.T) {
	t.Parallel()
	person := uuid.NewString()
	for _, c := range []struct {
		name, key string
		dto       func(operator string) any
	}{
		{"invoice", "issued_by_support", func(op string) any { return invoiceToDto(query.InvoiceView{IssuedByOperatorPersonID: op}) }},
		{"receipt", "cancelled_by_support", func(op string) any {
			return receiptToDto(query.ReceiptView{CancelledByOperatorPersonID: op})
		}},
	} {
		for op, want := range map[string]bool{person: true, "": false} {
			raw, err := json.Marshal(c.dto(op))
			require.NoError(t, err)
			require.NotContains(t, string(raw), "operator_person", "%s: the person is never on the wire", c.name)
			var got map[string]any
			require.NoError(t, json.Unmarshal(raw, &got))
			require.Equal(t, want, got[c.key], "%s %s", c.name, c.key)
		}
	}

	raw, err := os.ReadFile("../../../api/openapi.yaml")
	require.NoError(t, err)
	var spec map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &spec))
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	for schema, key := range map[string]string{"InvoiceDto": "issued_by_support", "ReceiptDto": "cancelled_by_support"} {
		body, err := yaml.Marshal(schemas[schema])
		require.NoError(t, err)
		require.NotContains(t, string(body), "operator_person_id", "%s names no person", schema)
		require.Contains(t, string(body), key, "%s carries %s", schema, key)
	}
}

// Final review contract Minor 5: an opening takes no payments (its money comes by credit applications), so its
// received_paise was 0 for good; OpeningReceivableDto no longer carries it, in the answer or in api/openapi.yaml.
func TestOpeningReceivableDto_CarriesNoReceived(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(openingReceivableToDto(query.OpeningReceivableView{OpenPaise: 5_000, AppliedInPaise: 2_000, OutstandingPaise: 3_000}))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "received_paise")

	spec, err := os.ReadFile("../../../api/openapi.yaml")
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(spec, &doc))
	body, err := yaml.Marshal(doc["components"].(map[string]any)["schemas"].(map[string]any)["OpeningReceivableDto"])
	require.NoError(t, err)
	require.NotContains(t, string(body), "received_paise")
	require.NotContains(t, string(body), "− received", "the outstanding adds up without it")
}
