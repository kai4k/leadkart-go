package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Fix round item 1: a credential replacement ends the person's sessions in the
// same unit of work. (Real-transaction behaviour: password_sessions_integration_test.go.)

// seedFamilyIn is an active session of owner in company tid.
func seedFamilyIn(t *testing.T, families *refreshtokentest.FakeRepository, owner person.ID, tid tenant.ID) refreshtoken.FamilyID {
	t.Helper()
	pair, err := refreshmint.Mint()
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	id := refreshtoken.FamilyID(ids.NewV7().String())
	f, err := refreshtoken.NewFamily(id, owner, tid, "unit", pair.Hash, 14*24*time.Hour, testNow)
	if err != nil {
		t.Fatalf("NewFamily: %v", err)
	}
	if err := families.Add(t.Context(), f); err != nil {
		t.Fatalf("families.Add: %v", err)
	}
	return id
}

func revokeReasonOf(f *refreshtoken.Family) string {
	if f == nil {
		return ""
	}
	return f.RevokeReason()
}

// After Handle returns, every family of the person in the company they changed the password of
// is revoked with the password_changed reason, the caller's included; other people's are
// untouched (another company of theirs: TestChangePassword_TouchesTheCurrentCompanysLoginOnly).
func TestChangePassword_RevokesEveryFamilyOfThePersonInTheCompany(t *testing.T) {
	t.Parallel()
	currentPlain := "correct horse battery staple"
	w := newPasswordMember(t, currentPlain)
	mine := []refreshtoken.FamilyID{seedFamilyIn(t, w.families, w.p.ID(), w.m.TenantID()), seedFamilyIn(t, w.families, w.p.ID(), w.m.TenantID())}
	other := seedFamilyIn(t, w.families, person.ID("someone-else"), w.m.TenantID())

	if err := w.plainHandler().Handle(t.Context(), w.change(currentPlain, "Tr0ub4dor&3-newly-strong-passphrase!")); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	for _, id := range mine {
		f, err := w.families.GetByID(t.Context(), id)
		if err != nil || !f.IsRevoked() || f.RevokeReason() != "password_changed" {
			t.Errorf("family %s: err %v reason %q; want revoked, password_changed", id, err, revokeReasonOf(f))
		}
	}
	if f, err := w.families.GetByID(t.Context(), other); err != nil || f.IsRevoked() {
		t.Errorf("another person's family must be untouched: err %v", err)
	}
}

// A rejected change (wrong current password) ends nothing.
func TestChangePassword_RejectedChangeRevokesNothing(t *testing.T) {
	t.Parallel()
	w := newPasswordMember(t, "real-current-pw")
	id := seedFamilyIn(t, w.families, w.p.ID(), w.m.TenantID())

	if err := w.plainHandler().Handle(t.Context(), w.change("wrong", "Tr0ub4dor&3-newly-strong-passphrase!")); !errors.Is(err, command.ErrIncorrectCurrentPassword) {
		t.Fatalf("err = %v, want ErrIncorrectCurrentPassword", err)
	}
	if f, err := w.families.GetByID(t.Context(), id); err != nil || f.IsRevoked() {
		t.Fatalf("a rejected change must not end the session: err %v", err)
	}
}

// A password change that lands between the rotation and the person read revokes
// the family in the transaction that rotates the stamp. The refresh re-reads the
// family after the person read and refuses: no token for the new stamp comes out
// of a revoked family.
func TestRefresh_FamilyRevokedAfterThePersonRead_IsRejected(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	rig.persons.afterGetByID = func() {
		fams, err := rig.families.ListActiveForPerson(t.Context(), fx.person.ID())
		if err != nil || len(fams) != 1 {
			t.Errorf("setup: active families = %d (%v)", len(fams), err)
			return
		}
		if err := rig.families.FakeRepository.UpdateByID(t.Context(), fams[0].ID(), func(f *refreshtoken.Family) (bool, error) {
			return true, f.Revoke("password_changed", testNow)
		}); err != nil {
			t.Errorf("setup: revoke: %v", err)
		}
	}

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("got %v, want ErrRefreshRejected", err)
	}
	if res.AccessToken != "" {
		t.Fatal("a token was minted from a family revoked after the person read")
	}
}
