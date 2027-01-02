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
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// OpeningFigures is an opening receivable's receivable as the projection keeps it (an opening takes no payments, so
// nothing is received against it): what is still owed (the stored outstanding, net of the applications: plan 2 Task 11) and the
// customer credit applied to it (its applied_in) and its own credit applied to other bills (its applied_out).
type OpeningFigures struct {
	OutstandingPaise int64
	AppliedInPaise   int64
	AppliedOutPaise  int64
}

// OpeningFiguresReader reads [OpeningFigures], declared with its consumer. No receivable row is
// [openingreceivable.ErrNotFound].
type OpeningFiguresReader interface {
	OpeningFigures(ctx context.Context, tenantID tenancy.ID, id openingreceivable.ID) (OpeningFigures, error)
}

// OpeningReceivableView is one opening receivable: its imported values, its figures and the due status
// derived on the company's business date.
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
	// AppliedInPaise is the customer credit applied to it, AppliedOutPaise its own credit applied to other bills (an
	// opening credit as a source); OutstandingPaise what is still owed, net of both.
	AppliedInPaise   int64
	AppliedOutPaise  int64
	OutstandingPaise int64
	ImportID         string
	CreatedAt        time.Time
	// MissingFields is the entry's gaps (completeness field codes): bill_number for a bill imported
	// without its number. Never nil.
	MissingFields []string
	// CreditNotes are the returns noted against the bill, oldest first. Never nil.
	CreditNotes []CreditNoteView

	Status      receivable.Status
	DaysPastDue int
	Bucket      receivable.Bucket
	// CancelledAt is zero while the entry stands; a cancelled one owes nothing.
	CancelledAt  time.Time
	CancelReason string
}

// OpeningCreditNoteLoader lists the credit notes of one opening bill.
type OpeningCreditNoteLoader interface {
	ListByOpeningReceivable(ctx context.Context, tenantID tenancy.ID, id openingreceivable.ID) ([]*creditnote.CreditNote, error)
}

// GetOpeningReceivableQuery selects one opening receivable under the caller's lead scope.
type GetOpeningReceivableQuery struct {
	TenantID tenancy.ID
	ID       openingreceivable.ID
	Scope    leadscope.Scope
}

// GetOpeningReceivableHandler reads one opening receivable.
type GetOpeningReceivableHandler struct {
	openings  OpeningReceivableLoader
	figures   OpeningFiguresReader
	notes     OpeningCreditNoteLoader
	leads     LeadSource
	customers customerNames
	policy    PolicyReader
	now       func() time.Time
}

// NewGetOpeningReceivableHandler wires the handler (WithPolicy required: the due status is derived on
// the company's business date).
func NewGetOpeningReceivableHandler(openings OpeningReceivableLoader, figures OpeningFiguresReader, notes OpeningCreditNoteLoader, leads LeadSource,
	opts ...Option,
) GetOpeningReceivableHandler {
	if openings == nil || figures == nil || notes == nil || leads == nil {
		panic("query: NewGetOpeningReceivableHandler openings, figures, notes and leads required")
	}
	st := newSettings(opts)
	if st.policy == nil {
		panic("query: NewGetOpeningReceivableHandler needs WithPolicy")
	}
	return GetOpeningReceivableHandler{
		openings: openings, figures: figures, notes: notes, leads: leads,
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
	today, soon, err := businessToday(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return OpeningReceivableView{}, fmt.Errorf("orders get_opening_receivable: %w", err)
	}
	notes, err := h.notes.ListByOpeningReceivable(ctx, q.TenantID, q.ID)
	if err != nil {
		return OpeningReceivableView{}, fmt.Errorf("orders get_opening_receivable: credit notes: %w", err)
	}
	noteViews := make([]CreditNoteView, 0, len(notes))
	for _, n := range notes {
		noteViews = append(noteViews, creditNoteView("", n, notes, h.now()))
	}
	owed := f.OutstandingPaise
	v := OpeningReceivableView{
		ID: o.ID().String(), CustomerLeadID: o.CustomerLeadID(), Kind: string(o.Kind()), Number: o.Number(),
		BillDate: o.BillDate(), DueOn: o.DueOn(), TermsDays: o.TermsDays(), BillAmountPaise: o.BillAmountPaise(),
		OpenPaise: o.OpenPaise(), AppliedInPaise: f.AppliedInPaise, AppliedOutPaise: f.AppliedOutPaise,
		OutstandingPaise: owed, ImportID: o.ImportID(), CreatedAt: o.CreatedAt(), MissingFields: completeness.Fields(o.MissingFields()),
		CreditNotes: noteViews,
		CancelledAt: o.CancelledAt(), CancelReason: o.CancelReason(),
		Status: receivable.StatusOf(o.DueOn(), owed, today, soon),
	}
	if o.Kind() == openingreceivable.KindOnAccount { // a credit on the account, never a paid bill (review M-2)
		v.Status = receivable.StatusOnAccount
	}
	cancelled := !o.CancelledAt().IsZero()
	if cancelled {
		v.Status = receivable.StatusCancelled
	}
	if !o.IsCredit() && !cancelled { // a credit is never aged (ruling 16)
		v.DaysPastDue = receivable.DaysPastDue(o.DueOn(), today)
		v.Bucket = receivable.BucketOf(v.DaysPastDue)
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

func (h GetOpeningReceivableHandler) visible(ctx context.Context, q GetOpeningReceivableQuery) (*openingreceivable.OpeningReceivable, error) {
	if q.TenantID.IsZero() || q.ID == "" {
		return nil, errors.New("orders get_opening_receivable: tenant and id required")
	}
	o, err := h.openings.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return nil, err
	}
	ok, err := leadVisible(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID), o.CustomerLeadID())
	if err != nil {
		return nil, fmt.Errorf("orders get_opening_receivable: scope: %w", err)
	}
	if !ok {
		return nil, openingreceivable.ErrNotFound
	}
	return o, nil
}
