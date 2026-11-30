package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// Refresh meets no per-address limit (owner decision 2026-11-29): its budget is the
// session's, keyed by the person the presented token's family belongs to (one device
// at a time, so the person is the session), so every device behind one office address
// refreshes on its own budget. Keying by the person, not the family id, bounds the
// limiter's keys by the number of people: a person who keeps the refresh token of
// every family they ever opened (each sign-in revokes the last) cannot fill the key
// table and lock every other session out (review PSR-M1). A refused refresh rotates
// nothing.
func TestRefresh_PerSessionAttemptBudget(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	budget := &spyAttempts{left: 1}
	h := rig.handler.WithAttemptLimiter(budget)

	first, err := h.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	_, err = h.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: first.RefreshTokenPlain})
	var tooMany *command.TooManyAttemptsError
	if !errors.As(err, &tooMany) || tooMany.RetryAfter <= 0 {
		t.Fatalf("second refresh over the budget: %v, want TooManyAttemptsError carrying the wait", err)
	}
	fam, err := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, first.RefreshTokenPlain))
	if err != nil {
		t.Fatal(err)
	}
	if len(budget.keys) != 2 || budget.keys[0] != fam.PersonID().String() || budget.keys[1] != fam.PersonID().String() {
		t.Fatalf("budget keyed by %v, want the person id %s twice", budget.keys, fam.PersonID())
	}
	if cur := fam.CurrentToken(); cur == nil || !cur.Hash().Equal(refreshmintHashOf(t, first.RefreshTokenPlain)) {
		t.Fatal("a refused refresh rotated the family")
	}
}

// A token that names no session spends no budget (there is no session to key), and is
// refused as before.
func TestRefresh_AnUnknownTokenSpendsNoBudget(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	budget := &spyAttempts{left: 5}
	h := rig.handler.WithAttemptLimiter(budget)
	if _, err := h.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: "not-a-token-anyone-was-given"}); !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("err = %v, want ErrRefreshRejected", err)
	}
	if len(budget.keys) != 0 {
		t.Fatalf("budget consulted for an unknown token: %v", budget.keys)
	}
}

// Reset-password meets no per-address limit either: a live reset token names the
// person, whose budget it spends before any password work. A token that names no live
// reset spends nothing.
func TestConfirmPasswordReset_PerPersonAttemptBudget(t *testing.T) {
	t.Parallel()
	addr, _ := email.New("alice@example.test")
	p := newPersonWithPassword(t, "current-pw")
	repo := newResettableRepo(t, p)
	if err := command.NewRequestPasswordResetHandler(repo, func() time.Time { return testNow }).
		Handle(t.Context(), command.RequestPasswordResetCommand{Email: addr}); err != nil {
		t.Fatal(err)
	}
	raw := repo.emailRequestedToken(t)
	budget := &spyAttempts{left: 0}
	h := command.NewConfirmPasswordResetHandler(repo, refreshtokentest.NewFakeRepository(), membershiptest.NewFakeRepository(), tenanttest.NewFakeRepository(), fakeUoW{}, passwordpolicy.Noop{}, func() time.Time { return testNow }).
		WithAttemptLimiter(budget)

	if err := h.Handle(t.Context(), command.ConfirmPasswordResetCommand{RawToken: "no-such-token", NewPassword: "Tr0ub4dor&3-newly-strong"}); !errors.Is(err, command.ErrResetTokenInvalid) {
		t.Fatalf("unknown token: %v", err)
	}
	if len(budget.keys) != 0 {
		t.Fatalf("budget consulted for a token that names no live reset: %v", budget.keys)
	}
	err := h.Handle(t.Context(), command.ConfirmPasswordResetCommand{RawToken: raw, NewPassword: "Tr0ub4dor&3-newly-strong"})
	var tooMany *command.TooManyAttemptsError
	if !errors.As(err, &tooMany) {
		t.Fatalf("over the budget: %v, want TooManyAttemptsError", err)
	}
	if len(budget.keys) != 1 || budget.keys[0] != p.ID().String() {
		t.Fatalf("budget keyed by %v, want the person id", budget.keys)
	}
	if p.PendingPasswordReset().IsZero() {
		t.Fatal("a refused confirmation consumed the reset")
	}
}
