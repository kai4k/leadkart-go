//go:build integration

// arch-test:no-timeout-needed — every test in this file uses the shared
//   pgtest container (per-package); pgxpool internal conn timeouts +
//   package-level `task ci:test:int -timeout=15m` already bound execution.
//
// arch-test:no-synctest — real Postgres transactions; no time-dependent logic.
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

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/seedtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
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
func (w ecrWorld) member(t *testing.T, tid tenancy.ID, addr string) (*person.Person, memberid.ID) {
	t.Helper()
	p := seedPerson(t, w.persons, addr)
	m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tid, memberid.ID(""), testNow)
	require.NoError(t, err)
	require.NoError(t, w.memberships.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), m))
	return p, m.ID()
}

func (w ecrWorld) file(t *testing.T, tid tenancy.ID, who memberid.ID, p *person.Person, newAddr string, approver emailchange.Approver, at time.Time) *emailchange.Request {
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

// TestEmailChangeRequestRepository shares one database between its cases, which run one at a time and seed what they read.
func TestEmailChangeRequestRepository(t *testing.T) {
	t.Parallel()
	repoFixture(t)                                                         // holds the database from the first case to the last
	t.Run("RoundTripOnePendingPerPersonAndIsolation", func(t *testing.T) { // arch-test:serial shares the parent's database
		w := newECRWorld(t)
		tn, other := seedTenant(t, w.tenants), seedTenant(t, w.tenants)
		p, requester := w.member(t, tn.ID(), faketest.New(t).Email("ecr-rt"))
		_, admin := w.member(t, tn.ID(), faketest.New(t).Email("ecr-rt-admin"))
		r := w.file(t, tn.ID(), requester, p, faketest.New(t).Email("ecr-rt-new"), emailchange.ApproverCompany, testNow)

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
		again := w.file(t, tn.ID(), requester, p, faketest.New(t).Email("ecr-rt-again"), emailchange.ApproverCompany, testNow.Add(2*time.Hour))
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
	})
	// Re-review 2 RR2-M5: a request moved to staff is stored as staff's: it leaves the company's queue
	// and joins the staff queue (?approver=platform).
	t.Run("RouteToStaffIsStored", func(t *testing.T) { // arch-test:serial shares the parent's database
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
	})
	// Review ACR-M13: the table itself refuses a decided row with no decider or two, a deny
	// without its reason and a reason on anything else, and the application role may not
	// delete a request (ADR 0071).
	t.Run("ChecksTheDecisionAndKeepsEveryRow", func(t *testing.T) { // arch-test:serial shares the parent's database
		w := newECRWorld(t)
		pool := repoFixture(t)
		tn := seedTenant(t, w.tenants)
		p, requester := w.member(t, tn.ID(), faketest.New(t).Email("ecr-check"))
		adminP, admin := w.member(t, tn.ID(), faketest.New(t).Email("ecr-check-admin"))
		r := w.file(t, tn.ID(), requester, p, faketest.New(t).Email("ecr-check-new"), emailchange.ApproverCompany, testNow)

		byMember, byOperator := pgconv.PgUUID(uuid.MustParse(admin.String())), pgconv.PgUUID(uuid.MustParse(adminP.ID().String()))
		reason, withdrawn := "no", "withdrawn"
		decidedAt := pgconv.PgRequiredTimestamp(testNow)
		for _, c := range []struct {
			name       string
			decision   db.UpdateEmailChangeRequestDecisionParams
			constraint string
		}{
			{"approved with no decider", db.UpdateEmailChangeRequestDecisionParams{State: "approved", DecidedAt: decidedAt}, "ck_email_change_requests_decider_named"},
			{"approved by both", db.UpdateEmailChangeRequestDecisionParams{State: "approved", DecidedAt: decidedAt, DecidedByMembershipID: byMember, DecidedByOperatorID: byOperator}, "ck_email_change_requests_one_decider|ck_email_change_requests_decider_named"},
			{"denied without its reason", db.UpdateEmailChangeRequestDecisionParams{State: "denied", DecidedAt: decidedAt, DecidedByMembershipID: byMember}, "ck_email_change_requests_decision_reason"},
			{"approved with a reason", db.UpdateEmailChangeRequestDecisionParams{State: "approved", DecidedAt: decidedAt, DecidedByMembershipID: byMember, DecisionReason: &reason}, "ck_email_change_requests_decision_reason"},
			{"cancelled naming a decider", db.UpdateEmailChangeRequestDecisionParams{State: "cancelled", CancelCause: &withdrawn, DecidedAt: decidedAt, DecidedByMembershipID: byMember}, "ck_email_change_requests_decider_named"},
		} {
			t.Run(c.name, func(t *testing.T) { // arch-test:serial — every case writes the one row, then rolls back
				tx, err := pool.Begin(t.Context())
				require.NoError(t, err)
				defer func() { require.NoError(t, tx.Rollback(t.Context())) }()
				rlstest.SetSessionPlatformLocal(t, t.Context(), tx)
				c.decision.ID, c.decision.Approver, c.decision.UpdatedAt = pgconv.PgUUID(uuid.MustParse(r.ID().String())), string(r.Approver()), decidedAt
				err = db.New(tx).UpdateEmailChangeRequestDecision(t.Context(), c.decision)
				require.Error(t, err)
				named := false
				for _, want := range strings.Split(c.constraint, "|") {
					named = named || strings.Contains(err.Error(), want)
				}
				require.True(t, named, "%s: %v, want a violation of %s", c.name, err, c.constraint)
			})
		}

		// The application role holds no DELETE on the table.
		mayDelete := seedtest.MayDeleteEmailChangeRequests(t.Context(), t, pool, "leadkart_app")
		require.False(t, mayDelete, "the application role may delete an email-change request")
	})
	t.Run("QueuesOldestFirstHistoryNewestFirstKeyset", func(t *testing.T) { // arch-test:serial shares the parent's database
		w := newECRWorld(t)
		tn, other := seedTenant(t, w.tenants), seedTenant(t, w.tenants)

		var company []emailchange.ID
		for i, addr := range []string{"ecr-q-a", "ecr-q-b", "ecr-q-c"} {
			p, m := w.member(t, tn.ID(), addr+"@example.test")
			company = append(company, w.file(t, tn.ID(), m, p, addr+"-new@example.test", emailchange.ApproverCompany, testNow.Add(time.Duration(i)*time.Minute)).ID())
		}
		op, om := w.member(t, tn.ID(), faketest.New(t).Email("ecr-q-owner"))
		staffs := w.file(t, tn.ID(), om, op, faketest.New(t).Email("ecr-q-owner-new"), emailchange.ApproverPlatform, testNow.Add(10*time.Minute))
		xp, xm := w.member(t, other.ID(), faketest.New(t).Email("ecr-q-x"))
		w.file(t, other.ID(), xm, xp, faketest.New(t).Email("ecr-q-x-new"), emailchange.ApproverCompany, testNow)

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
		newer := w.file(t, tn.ID(), om, op, faketest.New(t).Email("ecr-q-owner-newer"), emailchange.ApproverPlatform, testNow.Add(20*time.Minute))
		hist, err := w.requests.ListByRequester(t.Context(), tn.ID(), om, 1, pagination.Cursor{})
		require.NoError(t, err)
		require.Equal(t, []emailchange.ID{newer.ID()}, ecrIDs(hist))
		hist, err = w.requests.ListByRequester(t.Context(), tn.ID(), om, 1, decodeCursor(t, pagination.BindTenant(pagination.ListIdentityMyEmailChangeRequests, tn.ID()), hist.NextCursor))
		require.NoError(t, err)
		require.Equal(t, []emailchange.ID{staffs.ID()}, ecrIDs(hist))
	})
}
