//go:build integration

// arch-test:no-timeout-needed — every test in this file uses the shared
//   pgtest container (per-package); pgxpool internal conn timeouts +
//   package-level `task ci:test:int -timeout=15m` already bound execution.
//
// arch-test:no-synctest — real Postgres transactions; no time-dependent logic.
//
// arch-test:raw-sql-reason — the table's own CHECKs are proved by writing what the
// aggregate never would (a decided row with no decider, a deny without its reason), and
// the application role's privilege by the catalog (has_table_privilege).
//
// SQL-CONTRACT COVERAGE (ADR 0078): the email-change request repository round-trips every
// column, keeps one pending request per person (ErrPendingExists), isolates companies by
// row-level security (another company's id is ErrNotFound), lists a company's and the
// platform's pending queue oldest first and a requester's history newest first, keyset
// paginated. The plan gate is email_change_request_explain_integration_test.go.

package adapters_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type ecrWorld struct {
	persons     *adapters.PersonRepository
	memberships *adapters.MembershipRepository
	tenants     *adapters.TenantRepository
	requests    *adapters.EmailChangeRequestRepository
}

func newECRWorld(t *testing.T) ecrWorld {
	t.Helper()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	return ecrWorld{
		persons: adapters.NewPersonRepository(pool, tx), memberships: adapters.NewMembershipRepository(pool, tx),
		tenants: adapters.NewTenantRepository(pool, tx), requests: adapters.NewEmailChangeRequestRepository(pool, tx),
	}
}

// member seeds a person active in tid.
func (w ecrWorld) member(t *testing.T, tid tenant.ID, addr string) (*person.Person, membership.ID) {
	t.Helper()
	p := seedPerson(t, w.persons, addr)
	m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tid, membership.ID(""), testNow)
	require.NoError(t, err)
	require.NoError(t, w.memberships.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), m))
	return p, m.ID()
}

func (w ecrWorld) file(t *testing.T, tid tenant.ID, who membership.ID, p *person.Person, newAddr string, approver emailchange.Approver, at time.Time) *emailchange.Request {
	t.Helper()
	to, err := email.New(newAddr)
	require.NoError(t, err)
	r, err := emailchange.New(emailchange.ID(ids.NewV7().String()), tid, who, p.ID(), p.Email(), to, "my address changed", approver, 50, at)
	require.NoError(t, err)
	require.NoError(t, w.requests.Add(t.Context(), r))
	return r
}

func ecrIDs(p pagination.Page[*emailchange.Request]) []emailchange.ID {
	out := make([]emailchange.ID, 0, len(p.Items))
	for _, r := range p.Items {
		out = append(out, r.ID())
	}
	return out
}

func TestEmailChangeRequestRepository_RoundTripOnePendingPerPersonAndIsolation(t *testing.T) {
	t.Parallel()
	w := newECRWorld(t)
	tn, other := seedTenant(t, w.tenants), seedTenant(t, w.tenants)
	p, requester := w.member(t, tn.ID(), "ecr-rt@example.test")
	_, admin := w.member(t, tn.ID(), "ecr-rt-admin@example.test")
	r := w.file(t, tn.ID(), requester, p, "ecr-rt-new@example.test", emailchange.ApproverCompany, testNow)

	got, err := w.requests.GetByID(t.Context(), tn.ID(), r.ID())
	require.NoError(t, err)
	require.Equal(t, r.NewEmail(), got.NewEmail())
	require.Equal(t, p.Email(), got.CurrentEmail())
	require.Equal(t, emailchange.StatePending, got.State())
	require.Equal(t, emailchange.ApproverCompany, got.Approver())
	require.True(t, got.CreatedAt().Equal(testNow))

	// Another company never sees it; the platform scope (zero tenant) does.
	_, err = w.requests.GetByID(t.Context(), other.ID(), r.ID())
	require.ErrorIs(t, err, emailchange.ErrNotFound)
	_, err = w.requests.GetByID(t.Context(), "", r.ID())
	require.NoError(t, err)

	// One pending request per person, whatever the company.
	to, _ := email.New("ecr-rt-other@example.test")
	dup, err := emailchange.New(emailchange.ID(ids.NewV7().String()), tn.ID(), requester, p.ID(), p.Email(), to, "again", emailchange.ApproverCompany, 50, testNow)
	require.NoError(t, err)
	require.ErrorIs(t, w.requests.Add(t.Context(), dup), emailchange.ErrPendingExists)

	pending, err := w.requests.GetPendingForPerson(t.Context(), tn.ID(), p.ID())
	require.NoError(t, err)
	require.Equal(t, r.ID(), pending.ID())

	// A decision persists with its decider and time; a second writer sees it decided.
	require.NoError(t, w.requests.UpdateByID(t.Context(), tn.ID(), r.ID(), func(x *emailchange.Request) (bool, error) {
		return true, x.Deny(emailchange.Decider{Membership: admin}, "use the work address", testNow.Add(time.Hour))
	}))
	got, err = w.requests.GetByID(t.Context(), tn.ID(), r.ID())
	require.NoError(t, err)
	require.Equal(t, emailchange.StateDenied, got.State())
	require.Equal(t, admin, got.DecidedBy().Membership)
	require.Equal(t, "use the work address", got.DecisionReason())
	require.True(t, got.DecidedAt().Equal(testNow.Add(time.Hour)))
	_, err = w.requests.GetPendingForPerson(t.Context(), tn.ID(), p.ID())
	require.ErrorIs(t, err, emailchange.ErrNotFound)

	// Decided, the person may ask again; a cancel keeps its cause and no decider.
	again := w.file(t, tn.ID(), requester, p, "ecr-rt-again@example.test", emailchange.ApproverCompany, testNow.Add(2*time.Hour))
	require.NoError(t, w.requests.UpdateByID(t.Context(), tn.ID(), again.ID(), func(x *emailchange.Request) (bool, error) {
		return true, x.Cancel(emailchange.CancelWithdrawn, requester, testNow.Add(3*time.Hour))
	}))
	got, err = w.requests.GetByID(t.Context(), tn.ID(), again.ID())
	require.NoError(t, err)
	require.Equal(t, emailchange.CancelWithdrawn, got.CancelCause())
	require.Equal(t, emailchange.Decider{}, got.DecidedBy())

	// UpdateByID of another company's id is not found, and changes nothing.
	err = w.requests.UpdateByID(t.Context(), other.ID(), again.ID(), func(*emailchange.Request) (bool, error) { return true, nil })
	require.True(t, errors.Is(err, emailchange.ErrNotFound), "got %v", err)
}

// Re-review 2 RR2-M5: a request moved to staff is stored as staff's: it leaves the company's queue
// and joins the staff queue (?approver=platform).
func TestEmailChangeRequestRepository_RouteToStaffIsStored(t *testing.T) {
	t.Parallel()
	w := newECRWorld(t)
	tn := seedTenant(t, w.tenants)
	p, requester := w.member(t, tn.ID(), "ecr-route-"+ids.NewV7().String()+"@example.test")
	r := w.file(t, tn.ID(), requester, p, "ecr-route-new-"+ids.NewV7().String()+"@example.test", emailchange.ApproverCompany, testNow)

	require.NoError(t, w.requests.UpdateByID(t.Context(), tn.ID(), r.ID(), func(r *emailchange.Request) (bool, error) {
		return r.RouteToStaff(testNow.Add(time.Minute)), nil
	}))
	got, err := w.requests.GetByID(t.Context(), tn.ID(), r.ID())
	require.NoError(t, err)
	require.Equal(t, emailchange.ApproverPlatform, got.Approver())
	require.Equal(t, emailchange.StatePending, got.State())
	require.True(t, got.UpdatedAt().Equal(testNow.Add(time.Minute)))

	company, err := w.requests.ListPending(t.Context(), tn.ID(), emailchange.ApproverCompany, 50, pagination.Cursor{})
	require.NoError(t, err)
	require.NotContains(t, ecrIDs(company), r.ID())
	staff, err := w.requests.ListPending(t.Context(), tn.ID(), emailchange.ApproverPlatform, 50, pagination.Cursor{})
	require.NoError(t, err)
	require.Contains(t, ecrIDs(staff), r.ID())
}

// Review ACR-M13: the table itself refuses a decided row with no decider or two, a deny
// without its reason and a reason on anything else, and the application role may not
// delete a request (ADR 0071).
func TestEmailChangeRequestTable_ChecksTheDecisionAndKeepsEveryRow(t *testing.T) {
	t.Parallel()
	w := newECRWorld(t)
	pool := repoFixture(t)
	tn := seedTenant(t, w.tenants)
	p, requester := w.member(t, tn.ID(), "ecr-check@example.test")
	adminP, admin := w.member(t, tn.ID(), "ecr-check-admin@example.test")
	r := w.file(t, tn.ID(), requester, p, "ecr-check-new@example.test", emailchange.ApproverCompany, testNow)

	for _, c := range []struct{ name, set, constraint string }{
		{"approved with no decider", `state = 'approved', decided_at = now()`, "ck_email_change_requests_decider_named"},
		{"approved by both", `state = 'approved', decided_at = now(), decided_by_membership_id = $2, decided_by_operator_id = $3`, "ck_email_change_requests_one_decider|ck_email_change_requests_decider_named"},
		{"denied without its reason", `state = 'denied', decided_at = now(), decided_by_membership_id = $2`, "ck_email_change_requests_decision_reason"},
		{"approved with a reason", `state = 'approved', decided_at = now(), decided_by_membership_id = $2, decision_reason = 'no'`, "ck_email_change_requests_decision_reason"},
		{"cancelled naming a decider", `state = 'cancelled', cancel_cause = 'withdrawn', decided_at = now(), decided_by_membership_id = $2`, "ck_email_change_requests_decider_named"},
	} {
		t.Run(c.name, func(t *testing.T) { // arch-test:serial — every case writes the one row, then rolls back
			tx, err := pool.Begin(t.Context())
			require.NoError(t, err)
			defer func() { require.NoError(t, tx.Rollback(t.Context())) }()
			_, err = tx.Exec(t.Context(), `SELECT set_config('app.is_platform', 'true', true)`)
			require.NoError(t, err)
			_, err = tx.Exec(t.Context(), `UPDATE identity.email_change_requests SET `+c.set+` WHERE id = $1 AND $2::uuid IS NOT NULL AND $3::uuid IS NOT NULL`,
				r.ID().String(), admin.String(), adminP.ID().String())
			require.Error(t, err)
			named := false
			for _, want := range strings.Split(c.constraint, "|") {
				named = named || strings.Contains(err.Error(), want)
			}
			require.True(t, named, "%s: %v, want a violation of %s", c.name, err, c.constraint)
		})
	}

	// The application role holds no DELETE on the table.
	var mayDelete bool
	require.NoError(t, pool.QueryRow(t.Context(),
		`SELECT has_table_privilege('leadkart_app', 'identity.email_change_requests', 'DELETE')`).Scan(&mayDelete))
	require.False(t, mayDelete, "the application role may delete an email-change request")
}

func TestEmailChangeRequestRepository_QueuesOldestFirstHistoryNewestFirstKeyset(t *testing.T) {
	t.Parallel()
	w := newECRWorld(t)
	tn, other := seedTenant(t, w.tenants), seedTenant(t, w.tenants)

	var company []emailchange.ID
	for i, addr := range []string{"ecr-q-a", "ecr-q-b", "ecr-q-c"} {
		p, m := w.member(t, tn.ID(), addr+"@example.test")
		company = append(company, w.file(t, tn.ID(), m, p, addr+"-new@example.test", emailchange.ApproverCompany, testNow.Add(time.Duration(i)*time.Minute)).ID())
	}
	op, om := w.member(t, tn.ID(), "ecr-q-owner@example.test")
	staffs := w.file(t, tn.ID(), om, op, "ecr-q-owner-new@example.test", emailchange.ApproverPlatform, testNow.Add(10*time.Minute))
	xp, xm := w.member(t, other.ID(), "ecr-q-x@example.test")
	w.file(t, other.ID(), xm, xp, "ecr-q-x-new@example.test", emailchange.ApproverCompany, testNow)

	first, err := w.requests.ListPending(t.Context(), tn.ID(), emailchange.ApproverCompany, 2, pagination.Cursor{})
	require.NoError(t, err)
	require.Equal(t, company[:2], ecrIDs(first))
	require.True(t, first.HasMore)
	next, err := w.requests.ListPending(t.Context(), tn.ID(), emailchange.ApproverCompany, 2, decodeCursor(t, pagination.BindTenant(pagination.ListIdentityEmailChangeRequests, tn.ID()), first.NextCursor))
	require.NoError(t, err)
	require.Equal(t, company[2:], ecrIDs(next))
	require.False(t, next.HasMore)

	platform, err := w.requests.ListPending(t.Context(), "", emailchange.ApproverPlatform, 100, pagination.Cursor{})
	require.NoError(t, err)
	require.Contains(t, ecrIDs(platform), staffs.ID())
	for _, r := range platform.Items {
		require.Equal(t, emailchange.ApproverPlatform, r.Approver())
	}

	// The requester's history: newest first, every state.
	require.NoError(t, w.requests.UpdateByID(t.Context(), tn.ID(), staffs.ID(), func(x *emailchange.Request) (bool, error) {
		return true, x.Cancel(emailchange.CancelWithdrawn, om, testNow.Add(11*time.Minute))
	}))
	newer := w.file(t, tn.ID(), om, op, "ecr-q-owner-newer@example.test", emailchange.ApproverPlatform, testNow.Add(20*time.Minute))
	hist, err := w.requests.ListByRequester(t.Context(), tn.ID(), om, 1, pagination.Cursor{})
	require.NoError(t, err)
	require.Equal(t, []emailchange.ID{newer.ID()}, ecrIDs(hist))
	hist, err = w.requests.ListByRequester(t.Context(), tn.ID(), om, 1, decodeCursor(t, pagination.BindTenant(pagination.ListIdentityMyEmailChangeRequests, tn.ID()), hist.NextCursor))
	require.NoError(t, err)
	require.Equal(t, []emailchange.ID{staffs.ID()}, ecrIDs(hist))
}
