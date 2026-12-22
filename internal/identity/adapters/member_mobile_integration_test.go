//go:build integration

// arch-test:raw-sql-reason — sets mobile, then mobile_set_by_admin, one statement at a time: the pair
// has to be proved to move together and the column to refuse the flag without a number, which no
// single route write exercises.
//
// SQL-CONTRACT COVERAGE (lane OW): a member's mobile round-trips through every write path (one member,
// a team import chunk, a profile write); who set it (admin-set or the member's own; round 1,
// review I-2) round-trips beside it and the column refuses the flag without a number; uq_memberships_tenant_mobile refuses a number another current
// member of the company holds (ErrMobileTaken) and frees it when they leave; reactivating a leaver whose
// number is taken meanwhile is refused; the lookup by mobile answers current members of ONE company only.
// arch-test:no-timeout-needed — a handful of statements per test on t.Context().
//
// SQL-CONTRACT COVERAGE (lane OW): a member's mobile round-trips through every write path (one member,
// a team import chunk, a profile write); who set it (admin-set or the member's own; round 1,
// review I-2) round-trips beside it and the column refuses the flag without a number; uq_memberships_tenant_mobile refuses a number another current
// member of the company holds (ErrMobileTaken) and frees it when they leave; reactivating a leaver whose
// number is taken meanwhile is refused; the lookup by mobile answers current members of ONE company only.

package adapters_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

const (
	mobileA = "+919829012345"
	mobileB = "+919829054321"
)

// mobileMember imports one member of r.tn with mobile (as typed) through the batch path and answers it.
func (r importRig) mobileMember(t *testing.T, mobile string) (*membership.Membership, error) {
	t.Helper()
	ps := awaiting(t, 1)
	m, err := membership.NewImported(membership.ImportedMember{ID: membership.ID(ids.NewV7().String()), PersonID: ps[0].ID(),
		TenantID: r.tn, ImportID: ids.NewV7().String(), RoleIDs: []role.ID{r.role}, Mobile: mobile}, testNow)
	require.NoError(t, err)
	return m, r.writeChunk(t, ps, []*membership.Membership{m}, nil)
}

func (r importRig) setMobile(t *testing.T, id membership.ID, mobile string) error {
	t.Helper()
	return r.members.UpdateByID(ctxOf(t, r.tn), r.tn, id, func(m *membership.Membership) (bool, error) {
		return true, m.ChangeMobile(mobile, testNow)
	})
}

func TestMemberMobile_RoundTripsAndIsFoundByMobile(t *testing.T) {
	t.Parallel()
	r := newImportRig(t, repoFixture(t))
	m, err := r.mobileMember(t, "98290 12345")
	require.NoError(t, err)
	got, err := r.members.GetByID(ctxOf(t, r.tn), r.tn, m.ID())
	require.NoError(t, err)
	require.Equal(t, mobileA, got.Mobile())

	found, err := r.members.ListCurrentByMobiles(ctxOf(t, r.tn), r.tn, []string{mobileA, mobileB, ""})
	require.NoError(t, err)
	require.Equal(t, map[string]membership.MobileHolder{mobileA: {ID: m.ID(), SetByAdmin: true}}, found, "the team import's number is admin-set")

	// another company holds no member with this mobile, whatever this one does
	other := newImportRig(t, r.pool)
	none, err := other.members.ListCurrentByMobiles(ctxOf(t, other.tn), other.tn, []string{mobileA})
	require.NoError(t, err)
	require.Empty(t, none)
	// and the other company may give the same number to its own member
	_, err = other.mobileMember(t, mobileA)
	require.NoError(t, err)
}

func TestMemberMobile_TheIndexRefusesASecondCurrentHolder(t *testing.T) {
	t.Parallel()
	r := newImportRig(t, repoFixture(t))
	_, err := r.mobileMember(t, mobileA)
	require.NoError(t, err)

	// the batch insert
	_, err = r.mobileMember(t, mobileA)
	require.ErrorIs(t, err, membership.ErrMobileTaken)

	// a profile write
	second, err := r.mobileMember(t, mobileB)
	require.NoError(t, err)
	require.ErrorIs(t, r.setMobile(t, second.ID(), mobileA), membership.ErrMobileTaken)
	got, err := r.members.GetByID(ctxOf(t, r.tn), r.tn, second.ID())
	require.NoError(t, err)
	require.Equal(t, mobileB, got.Mobile(), "the refused write changed nothing")

	// one member added by hand (Add)
	ps := awaiting(t, 1)
	m, err := membership.New(membership.ID(ids.NewV7().String()), ps[0].ID(), r.tn, "", testNow)
	require.NoError(t, err)
	require.NoError(t, m.ChangeMobile(mobileA, testNow))
	err = r.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		if err := r.persons.AddMany(ctx, ps); err != nil {
			return err
		}
		return r.members.Add(ctx, m)
	})
	require.ErrorIs(t, err, membership.ErrMobileTaken)
}

// A member who left keeps the number on record, no longer counts, and frees it; bringing them back while
// someone else holds it is refused.
func TestMemberMobile_ALeaverFreesTheNumber(t *testing.T) {
	t.Parallel()
	r := newImportRig(t, repoFixture(t))
	leaver, err := r.mobileMember(t, mobileA)
	require.NoError(t, err)
	require.NoError(t, r.members.UpdateByID(ctxOf(t, r.tn), r.tn, leaver.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.MarkLeft("moved on", membership.HandoverPlan{}, testNow)
	}))
	found, err := r.members.ListCurrentByMobiles(ctxOf(t, r.tn), r.tn, []string{mobileA})
	require.NoError(t, err)
	require.Empty(t, found, "a leaver is no owner")
	kept, err := r.members.GetByID(ctxOf(t, r.tn), r.tn, leaver.ID())
	require.NoError(t, err)
	require.Equal(t, mobileA, kept.Mobile(), "the leaver keeps the number on record")

	successor, err := r.mobileMember(t, mobileA)
	require.NoError(t, err, "the number is free once its holder left")
	found, err = r.members.ListCurrentByMobiles(ctxOf(t, r.tn), r.tn, []string{mobileA})
	require.NoError(t, err)
	require.Equal(t, map[string]membership.MobileHolder{mobileA: {ID: successor.ID(), SetByAdmin: true}}, found)

	err = r.members.UpdateByID(ctxOf(t, r.tn), r.tn, leaver.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.Reactivate(testNow)
	})
	require.ErrorIs(t, err, membership.ErrMobileTaken)
}

// The database keeps the rule too: a stored mobile is the E.164 form of an Indian mobile.
func TestMemberMobile_TheColumnHoldsOnlyAnIndianMobile(t *testing.T) {
	t.Parallel()
	r := newImportRig(t, repoFixture(t))
	m, err := r.mobileMember(t, "")
	require.NoError(t, err)
	err = r.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		tx, _ := pg.TxFromContext(ctx)
		_, err := tx.Exec(ctx, `UPDATE identity.tenant_memberships SET mobile = '9829012345' WHERE id = $1`, m.ID().String())
		return err
	})
	require.ErrorContains(t, err, "chk_memberships_mobile_e164")
}

// Lane OW round 1 (review I-2): who set the number round-trips through every write path and the lookup by
// mobile answers it (the clash check counts every holder; the owner directory only admin-set ones).
func TestMemberMobile_WhoSetItRoundTrips(t *testing.T) {
	t.Parallel()
	r := newImportRig(t, repoFixture(t))
	m, err := r.mobileMember(t, "")
	require.NoError(t, err)
	holder := func() membership.MobileHolder {
		t.Helper()
		got, err := r.members.GetByID(ctxOf(t, r.tn), r.tn, m.ID())
		require.NoError(t, err)
		found, err := r.members.ListCurrentByMobiles(ctxOf(t, r.tn), r.tn, []string{got.Mobile()})
		require.NoError(t, err)
		require.Equal(t, got.MobileSetByAdmin(), found[got.Mobile()].SetByAdmin, "the aggregate and the lookup agree")
		return found[got.Mobile()]
	}
	change := func(f func(*membership.Membership) error) {
		t.Helper()
		require.NoError(t, r.members.UpdateByID(ctxOf(t, r.tn), r.tn, m.ID(), func(m *membership.Membership) (bool, error) {
			return true, f(m)
		}))
	}

	change(func(m *membership.Membership) error { return m.ChangeOwnMobile(mobileA, testNow) })
	require.Equal(t, membership.MobileHolder{ID: m.ID()}, holder(), "the member's own number is held, not admin-set")
	change(func(m *membership.Membership) error { return m.ChangeMobile(mobileA, testNow) })
	require.Equal(t, membership.MobileHolder{ID: m.ID(), SetByAdmin: true}, holder(), "an admin's re-save endorses it")
	change(func(m *membership.Membership) error { return m.ChangeMobile("", testNow) })
	got, err := r.members.GetByID(ctxOf(t, r.tn), r.tn, m.ID())
	require.NoError(t, err)
	require.False(t, got.MobileSetByAdmin(), "no number, nothing admin-set")

	// the batch insert and Add store it too (TestMemberMobile_RoundTripsAndIsFoundByMobile reads the batch's)
	ps := awaiting(t, 1)
	added, err := membership.New(membership.ID(ids.NewV7().String()), ps[0].ID(), r.tn, "", testNow)
	require.NoError(t, err)
	require.NoError(t, added.ChangeMobile(mobileB, testNow))
	require.NoError(t, r.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		if err := r.persons.AddMany(ctx, ps); err != nil {
			return err
		}
		return r.members.Add(ctx, added)
	}))
	found, err := r.members.ListCurrentByMobiles(ctxOf(t, r.tn), r.tn, []string{mobileB})
	require.NoError(t, err)
	require.Equal(t, map[string]membership.MobileHolder{mobileB: {ID: added.ID(), SetByAdmin: true}}, found)

	// the database refuses an admin-set flag without a number
	err = r.tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		tx, _ := pg.TxFromContext(ctx)
		_, err := tx.Exec(ctx, `UPDATE identity.tenant_memberships SET mobile_set_by_admin = true WHERE id = $1`, m.ID().String())
		return err
	})
	require.ErrorContains(t, err, "chk_memberships_mobile_set_by_admin")
}
