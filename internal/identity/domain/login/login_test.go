package login_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

var now = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func owner() login.Owner {
	return login.Owner{MembershipID: "m-x", PersonID: "p-1", TenantID: "t-x"}
}

func hash(t *testing.T, salt string) person.PasswordHash {
	t.Helper()
	h, err := person.NewPasswordHash("$argon2id$v=19$m=19456,t=2,p=1$" + salt + "c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func fresh(t *testing.T) *login.Login {
	t.Helper()
	l, err := login.New(owner(), person.NewSecurityStamp(ids.NewV7()))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestNew_HasNoCredentialAFreshStampAndNoEvent(t *testing.T) {
	t.Parallel()
	l := fresh(t)
	if l.HasCredential() || l.MustChangePassword() || l.SecurityStamp().IsZero() || l.PullEvents() != nil {
		t.Fatalf("new login: credential %v, must change %v, stamp zero %v", l.HasCredential(), l.MustChangePassword(), l.SecurityStamp().IsZero())
	}
	for name, o := range map[string]login.Owner{
		"no membership": {PersonID: "p", TenantID: "t"},
		"no person":     {MembershipID: "m", TenantID: "t"},
		"no company":    {MembershipID: "m", PersonID: "p"},
	} {
		if _, err := login.New(o, person.NewSecurityStamp(ids.NewV7())); !errors.Is(err, login.ErrInvalid) {
			t.Errorf("%s: err %v, want ErrInvalid", name, err)
		}
	}
}

func TestIssueInitialPassword_IsThisMembershipsTemporaryPassword(t *testing.T) {
	t.Parallel()
	l := fresh(t)
	before := l.SecurityStamp()
	if err := l.IssueInitialPassword(hash(t, "a"), person.NewSecurityStamp(ids.NewV7()), "admin", now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if !l.HasCredential() || !l.MustChangePassword() || l.SecurityStamp() == before || !l.TemporaryPasswordExpiresAt().Equal(now.Add(time.Hour)) {
		t.Fatalf("issued: credential %v must change %v stamp moved %v expiry %v", l.HasCredential(), l.MustChangePassword(), l.SecurityStamp() != before, l.TemporaryPasswordExpiresAt())
	}
	evs := l.PullEvents()
	if len(evs) != 2 {
		t.Fatalf("events %#v", evs)
	}
	issued, ok := evs[0].(login.InitialPasswordIssuedEvent)
	if !ok || issued.Owner != owner() || issued.By != "admin" {
		t.Fatalf("first event %#v", evs[0])
	}
	if _, ok := evs[1].(login.PasswordChangedEvent); !ok {
		t.Fatalf("second event %#v", evs[1])
	}
	for name, err := range map[string]error{
		"no hash":     fresh(t).IssueInitialPassword(person.PasswordHash{}, person.NewSecurityStamp(ids.NewV7()), "", now.Add(time.Hour), now),
		"by themself": fresh(t).IssueInitialPassword(hash(t, "a"), person.NewSecurityStamp(ids.NewV7()), "p-1", now.Add(time.Hour), now),
		"no lifetime": fresh(t).IssueInitialPassword(hash(t, "a"), person.NewSecurityStamp(ids.NewV7()), "", now, now),
	} {
		if !errors.Is(err, login.ErrInvalid) {
			t.Errorf("%s: err %v, want ErrInvalid", name, err)
		}
	}
}

func TestResetPasswordByAdmin_ReplacesOnlyThisLogin(t *testing.T) {
	t.Parallel()
	l := fresh(t)
	before := l.SecurityStamp()
	if err := l.ResetPasswordByAdmin(hash(t, "b"), person.NewSecurityStamp(ids.NewV7()), "admin", now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if !l.MustChangePassword() || l.SecurityStamp() == before || l.PasswordHash() != hash(t, "b") {
		t.Fatal("the reset did not replace the credential")
	}
	evs := l.PullEvents()
	if r, ok := evs[0].(login.PasswordResetByAdminEvent); !ok || r.By != "admin" || r.Owner != owner() {
		t.Fatalf("events %#v", evs)
	}
	for name, err := range map[string]error{
		"no hash":     fresh(t).ResetPasswordByAdmin(person.PasswordHash{}, person.NewSecurityStamp(ids.NewV7()), "admin", now.Add(time.Hour), now),
		"no author":   fresh(t).ResetPasswordByAdmin(hash(t, "b"), person.NewSecurityStamp(ids.NewV7()), "", now.Add(time.Hour), now),
		"by themself": fresh(t).ResetPasswordByAdmin(hash(t, "b"), person.NewSecurityStamp(ids.NewV7()), "p-1", now.Add(time.Hour), now),
		"no lifetime": fresh(t).ResetPasswordByAdmin(hash(t, "b"), person.NewSecurityStamp(ids.NewV7()), "admin", now, now),
	} {
		if !errors.Is(err, login.ErrInvalid) {
			t.Errorf("%s: err %v, want ErrInvalid", name, err)
		}
	}
}

func TestChangePassword_EndsTheForcedChangeAndRotatesTheStamp(t *testing.T) {
	t.Parallel()
	l := fresh(t)
	if err := l.IssueInitialPassword(hash(t, "a"), person.NewSecurityStamp(ids.NewV7()), "", now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	_ = l.PullEvents()
	before := l.SecurityStamp()
	if err := l.ChangePassword(hash(t, "c"), person.NewSecurityStamp(ids.NewV7()), now); err != nil {
		t.Fatal(err)
	}
	if l.MustChangePassword() || !l.TemporaryPasswordExpiresAt().IsZero() || l.SecurityStamp() == before {
		t.Fatal("the change kept the temporary state or the stamp")
	}
	if evs := l.PullEvents(); len(evs) != 1 {
		t.Fatalf("events %#v", evs)
	}
	if err := l.ChangePassword(person.PasswordHash{}, person.NewSecurityStamp(ids.NewV7()), now); !errors.Is(err, login.ErrInvalid) {
		t.Fatalf("zero hash: %v", err)
	}
}

func TestTemporaryPassword_LifetimeAndExpiry(t *testing.T) {
	t.Parallel()
	l := fresh(t)
	if l.ExpireTemporaryPassword(now) {
		t.Fatal("no temporary password to end")
	}
	if err := l.IssueInitialPassword(hash(t, "a"), person.NewSecurityStamp(ids.NewV7()), "", now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if l.TemporaryPasswordExpired(now) || !l.TemporaryPasswordExpired(now.Add(time.Hour)) {
		t.Fatal("lifetime boundaries")
	}
	if !l.ExpireTemporaryPassword(now) || !l.TemporaryPasswordExpired(now) || l.ExpireTemporaryPassword(now) {
		t.Fatal("expire ends it once")
	}
}

func TestRotateSecurityStamp_RecordsTheReason(t *testing.T) {
	t.Parallel()
	l := fresh(t)
	before := l.SecurityStamp()
	if err := l.RotateSecurityStamp("role_assigned", person.NewSecurityStamp(ids.NewV7()), now); err != nil {
		t.Fatal(err)
	}
	evs := l.PullEvents()
	if r, ok := evs[0].(login.SecurityStampRotatedEvent); !ok || r.Reason != "role_assigned" || l.SecurityStamp() == before {
		t.Fatalf("events %#v", evs)
	}
	if err := l.RotateSecurityStamp(" ", person.NewSecurityStamp(ids.NewV7()), now); !errors.Is(err, login.ErrInvalid) {
		t.Fatalf("blank reason: %v", err)
	}
}

func TestUnmarshalFromDB_IsSilent(t *testing.T) {
	t.Parallel()
	l := login.UnmarshalFromDB(login.Snapshot{Owner: owner(), PasswordHash: hash(t, "a"), SecurityStamp: person.NewSecurityStamp(ids.NewV7()), MustChangePassword: true})
	if l.PullEvents() != nil || l.Owner() != owner() || !l.MustChangePassword() {
		t.Fatal("rehydration")
	}
}
