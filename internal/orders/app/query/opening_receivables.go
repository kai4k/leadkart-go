package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// OpeningFigures is an opening receivable's receivable as the projection keeps it: what was received
// against it and what is still owed, and the part of that the customer's opening credits cover,
// read-side, oldest first (preflight m16).
type OpeningFigures struct {
	ReceivedPaise      int64
	OutstandingPaise   int64
	CreditAppliedPaise int64
}

// OpeningFiguresReader reads [OpeningFigures], declared with its consumer. No receivable row is
// [openingreceivable.ErrNotFound].
type OpeningFiguresReader interface {
	OpeningFigures(ctx context.Context, tenantID tenant.ID, id openingreceivable.ID) (OpeningFigures, error)
}

// OpeningReceivableView is one opening receivable: its imported values, its figures, the due status
// derived on the company's business date, and its payments, oldest first.
type OpeningReceivableView struct {
	ID                string
	CustomerLeadID    string
	CustomerName      string
	CustomerPhoneE164 string
	Kind              string
	Number            string
	BillDate          time.Time
	DueOn             time.Time
	TermsDays         int
	BillAmountPaise   *int64
	OpenPaise         int64
	ReceivedPaise     int64
	// CreditAppliedPaise is what the customer's opening credits cover; OutstandingPaise what is left.
	CreditAppliedPaise int64
	OutstandingPaise   int64
	ImportID           string
	CreatedAt          time.Time
	// MissingFields is the entry's gaps (completeness field codes): bill_number for a bill imported
	// without its number. Never nil.
	MissingFields []string

	Status      receivable.Status
	DaysPastDue int
	Bucket      receivable.Bucket

	Payments []PaymentView
}

// GetOpeningReceivableQuery selects one opening receivable under the caller's lead scope.
type GetOpeningReceivableQuery struct {
	TenantID tenant.ID
	ID       openingreceivable.ID
	Scope    leadscope.Scope
}

// GetOpeningReceivableHandler reads one opening receivable.
type GetOpeningReceivableHandler struct {
	openings  OpeningReceivableLoader
	figures   OpeningFiguresReader
	payments  PaymentReadModel
	leads     LeadSource
	customers customerNames
	policy    PolicyReader
	now       func() time.Time
}

// NewGetOpeningReceivableHandler wires the handler (WithPolicy required: the due status is derived on
// the company's business date).
func NewGetOpeningReceivableHandler(openings OpeningReceivableLoader, figures OpeningFiguresReader, payments PaymentReadModel,
	leads LeadSource, opts ...Option,
) GetOpeningReceivableHandler {
	if openings == nil || figures == nil || payments == nil || leads == nil {
		panic("query: NewGetOpeningReceivableHandler openings, figures, payments and leads required")
	}
	st := newSettings(opts)
	if st.policy == nil {
		panic("query: NewGetOpeningReceivableHandler needs WithPolicy")
	}
	return GetOpeningReceivableHandler{
		openings: openings, figures: figures, payments: payments, leads: leads,
		customers: customerNames{st.customers}, policy: st.policy, now: st.now,
	}
}

// Handle returns the view, or [openingreceivable.ErrNotFound] when the opening is unknown or its
// customer is outside the caller's scope (the same answer, ADR 0075).
func (h GetOpeningReceivableHandler) Handle(ctx context.Context, q GetOpeningReceivableQuery) (OpeningReceivableView, error) {
	o, err := h.visible(ctx, q)
	if err != nil {
		return OpeningReceivableView{}, err
	}
	f, err := h.figures.OpeningFigures(ctx, q.TenantID, q.ID)
	if err != nil {
		return OpeningReceivableView{}, fmt.Errorf("orders get_opening_receivable: figures: %w", err)
	}
	ps, err := h.payments.ListByOpeningReceivable(ctx, q.TenantID, q.ID)
	if err != nil {
		return OpeningReceivableView{}, fmt.Errorf("orders get_opening_receivable: payments: %w", err)
	}
	today, soon, err := businessToday(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return OpeningReceivableView{}, fmt.Errorf("orders get_opening_receivable: %w", err)
	}
	owed := f.OutstandingPaise - f.CreditAppliedPaise
	v := OpeningReceivableView{
		ID: o.ID().String(), CustomerLeadID: o.CustomerLeadID(), Kind: string(o.Kind()), Number: o.Number(),
		BillDate: o.BillDate(), DueOn: o.DueOn(), TermsDays: o.TermsDays(), BillAmountPaise: o.BillAmountPaise(),
		OpenPaise: o.OpenPaise(), ReceivedPaise: f.ReceivedPaise, CreditAppliedPaise: f.CreditAppliedPaise,
		OutstandingPaise: owed, ImportID: o.ImportID(), CreatedAt: o.CreatedAt(), MissingFields: completeness.Fields(o.MissingFields()),
		Status: receivable.StatusOf(o.DueOn(), owed, today, soon), Payments: make([]PaymentView, 0, len(ps)),
	}
	if o.Kind() == openingreceivable.KindOnAccount { // a credit on the account, never a paid bill (review M-2)
		v.Status = receivable.StatusOnAccount
	}
	if !o.IsCredit() { // a credit is never aged (ruling 16)
		v.DaysPastDue = receivable.DaysPastDue(o.DueOn(), today)
		v.Bucket = receivable.BucketOf(v.DaysPastDue)
	}
	for _, p := range ps {
		v.Payments = append(v.Payments, paymentViewOf(p))
	}
	one := []OpeningReceivableView{v}
	if err := fill(ctx, h.customers, q.TenantID, one,
		func(v *OpeningReceivableView) string { return v.CustomerLeadID },
		func(v *OpeningReceivableView, k leadcontact.Contact) {
			v.CustomerName, v.CustomerPhoneE164 = k.Name, k.PhoneE164
		},
	); err != nil {
		return OpeningReceivableView{}, fmt.Errorf("orders get_opening_receivable: %w", err)
	}
	return one[0], nil
}

// InScope is the light probe a payment runs first: the opening and the lead scope only.
// [openingreceivable.ErrNotFound] when unknown or out of scope.
func (h GetOpeningReceivableHandler) InScope(ctx context.Context, q GetOpeningReceivableQuery) error {
	_, err := h.visible(ctx, q)
	return err
}

func (h GetOpeningReceivableHandler) visible(ctx context.Context, q GetOpeningReceivableQuery) (*openingreceivable.OpeningReceivable, error) {
	if q.TenantID.IsZero() || q.ID == "" {
		return nil, errors.New("orders get_opening_receivable: tenant and id required")
	}
	o, err := h.openings.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return nil, err
	}
	ok, err := LeadVisible(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID), o.CustomerLeadID())
	if err != nil {
		return nil, fmt.Errorf("orders get_opening_receivable: scope: %w", err)
	}
	if !ok {
		return nil, openingreceivable.ErrNotFound
	}
	return o, nil
}
