package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
)

// customerCredits answers fixed credits in no order and counts its reads.
type customerCredits struct {
	credits []query.CustomerCredit
	reads   int
}

func (c *customerCredits) CustomerCredits(context.Context, tenant.ID, string) ([]query.CustomerCredit, error) {
	c.reads++
	return append([]query.CustomerCredit(nil), c.credits...), nil
}

// countedPolicy is policyAt that counts its reads.
type countedPolicy struct {
	policyAt
	reads *int
}

func (p countedPolicy) ReadPolicy(ctx context.Context, tid tenant.ID) (commercepolicy.Versioned, error) {
	*p.reads++
	return p.policyAt.ReadPolicy(ctx, tid)
}

// A customer's credits, oldest date first (then by id), and their sum, the credit to apply. A receipt is dated its
// received_on and an opening its bill date as the reader reads them; an invoice its business day of issue at the
// company's offset (an invoice issued at 20:00 UTC on 14 December is the 15th's in India), read from the policy only when
// an invoice is among them.
func TestGetCustomerCredits_OldestFirstAndTheirSum(t *testing.T) {
	t.Parallel()
	lead := uuid.NewString()
	leads := &leadsFake{assignee: map[string]string{lead: scopeMe}}
	receipt := query.CustomerCredit{SourceKind: creditapplication.SourceReceipt, SourceID: "b", Number: "RCT-0002", Date: d("2026-12-15"), AvailablePaise: 4_000}
	opening := query.CustomerCredit{SourceKind: creditapplication.SourceOpening, SourceID: "c", Number: "OA-1", Date: d("2026-04-01"), AvailablePaise: 2_500}
	invoice := query.CustomerCredit{SourceKind: creditapplication.SourceInvoice, SourceID: "a", Number: "INV/2026-27/0004",
		IssuedAt: time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC), AvailablePaise: 700}
	reader := &customerCredits{credits: []query.CustomerCredit{receipt, opening, invoice}}
	reads := 0
	h := query.NewGetCustomerCreditsHandler(reader, leads, query.WithPolicy(countedPolicy{policyAt{offsetMinutes: 330}, &reads}))

	got, err := h.Handle(t.Context(), query.GetCustomerCreditsQuery{TenantID: tenant.ID(scopeTenant), CustomerLeadID: lead, Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, int64(4_000+2_500+700), got.CreditToApplyPaise)
	invoice.Date = d("2026-12-15")
	require.Equal(t, []query.CustomerCredit{opening, invoice, receipt}, got.Credits, "oldest date first; the same date by id")
	require.Equal(t, 1, reads)

	reads = 0
	reader.credits = []query.CustomerCredit{receipt, opening}
	got, err = h.Handle(t.Context(), query.GetCustomerCreditsQuery{TenantID: tenant.ID(scopeTenant), CustomerLeadID: lead, Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, []query.CustomerCredit{opening, receipt}, got.Credits)
	require.Zero(t, reads, "no invoice, no policy read")

	reader.credits = nil
	got, err = h.Handle(t.Context(), query.GetCustomerCreditsQuery{TenantID: tenant.ID(scopeTenant), CustomerLeadID: lead, Scope: leadscope.All()})
	require.NoError(t, err)
	require.Zero(t, got.CreditToApplyPaise)
	require.NotNil(t, got.Credits, "no credit is an empty list")
}

// ADR 0075: a customer outside the caller's lead scope is as one that is not there, and one not there is that answer
// whatever the caller's scope (ErrCustomerNotFound); the credits are never read. A lookup's fault is never a not-found.
func TestGetCustomerCredits_OutsideTheScopeIsNotFound(t *testing.T) {
	t.Parallel()
	mine, theirs := uuid.NewString(), uuid.NewString()
	leads := &leadsFake{assignee: map[string]string{mine: scopeMe, theirs: scopePeer}}
	reader := &customerCredits{}
	h := query.NewGetCustomerCreditsHandler(reader, leads, query.WithPolicy(policyAt{offsetMinutes: 330}))
	me := scopeOf(t, leadscope.Input{MembershipID: scopeMe})
	ask := func(lead string, scope leadscope.Scope) error {
		_, err := h.Handle(t.Context(), query.GetCustomerCreditsQuery{TenantID: tenant.ID(scopeTenant), CustomerLeadID: lead, Scope: scope})
		return err
	}

	require.NoError(t, ask(mine, me))
	require.NoError(t, ask(theirs, leadscope.All()))
	require.Equal(t, 2, reader.reads)
	require.ErrorIs(t, ask(theirs, me), query.ErrCustomerNotFound)
	require.ErrorIs(t, ask(uuid.NewString(), me), query.ErrCustomerNotFound)
	require.ErrorIs(t, ask(uuid.NewString(), leadscope.All()), query.ErrCustomerNotFound, "not there, to the whole company too")
	require.Equal(t, 2, reader.reads, "never read outside the scope")

	failing := query.NewGetCustomerCreditsHandler(reader, &leadsFake{err: errors.New("the directory is down")}, query.WithPolicy(policyAt{}))
	_, err := failing.Handle(t.Context(), query.GetCustomerCreditsQuery{TenantID: tenant.ID(scopeTenant), CustomerLeadID: mine, Scope: leadscope.All()})
	require.Error(t, err)
	require.NotErrorIs(t, err, query.ErrCustomerNotFound)
}
