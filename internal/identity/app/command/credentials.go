package command

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Admin-managed sign-in (ADR 0078): LeadKart sends no email, so an admin changes a
// member's email or resets their password, and approves a member's own email-change
// request. A person's sign-in is global (one person, a member of several companies over
// time): a company admin acts only on a person whose ACTIVE membership is in the admin's
// company (review ACR-I2); a person active elsewhere is that company's, and owners and
// super-admin members are LeadKart staff's, through the platform surface.

// ErrNotAllowedCrossCompany means the person is active in another company, so this
// company does not change their sign-in or decide their request. Wire: 403
// not_allowed_cross_company.
var ErrNotAllowedCrossCompany = errors.New("credentials: the person is active in another company")

// ErrCredentialsMemberInactive means the member is not active in the company, so the company
// does not change their sign-in. Wire: 409 user_inactive.
var ErrCredentialsMemberInactive = errors.New("credentials: the member is not active in this company")

// ErrEmailTaken means another person signs in with the address. Wire: 409 email_taken.
var ErrEmailTaken = errors.New("credentials: the email is already in use")

// Revocation reasons of the refresh families a credential change ends.
const (
	revokeReasonEmailChanged  = "email_changed"
	revokeReasonPasswordReset = "password_reset"
)

// credentialStore is what every credential change writes through: the person, their
// refresh families, and the pending email-change request a direct edit cancels.
type credentialStore struct {
	persons  person.Repository
	families refreshtoken.Repository
	requests emailchange.Repository
	taken    metric.Int64Counter // nil when the meter refused it
}

// newCredentialStore builds the store and its email_taken counter (review ACR-I1: a
// rising count is someone probing which addresses sign in).
func newCredentialStore(persons person.Repository, families refreshtoken.Repository, requests emailchange.Repository) credentialStore {
	taken, err := otel.Meter("leadkart/identity").Int64Counter("leadkart.identity.email_taken_refusals",
		metric.WithDescription("Email changes and email-change requests refused because another person signs in with the address."))
	if err != nil {
		taken = nil
	}
	return credentialStore{persons: persons, families: families, requests: requests, taken: taken}
}

// applyEmail replaces the person's email (rotating the stamp), ends every refresh family
// of the person, all in the caller's transaction. [ErrEmailTaken] when another person
// holds the address, now or by a racing write (the unique index).
func (s credentialStore) applyEmail(ctx context.Context, id person.ID, addr email.Address, how person.EmailChange, now time.Time) error {
	if err := s.refuseTaken(ctx, id, addr); err != nil {
		return err
	}
	err := s.persons.UpdateByID(ctx, id, func(p *person.Person) (bool, error) {
		return true, p.ChangeEmail(addr, how, now)
	})
	switch {
	case errors.Is(err, person.ErrEmailTaken):
		return ErrEmailTaken
	case errors.Is(err, person.ErrNotFound):
		return ErrPersonNotFound
	case err != nil:
		return err
	}
	return revokeFamilies(ctx, s.families, id, "", revokeReasonEmailChanged, now)
}

// refuseTaken answers [ErrEmailTaken] when a person other than id signs in with addr.
func (s credentialStore) refuseTaken(ctx context.Context, id person.ID, addr email.Address) error {
	holder, err := s.persons.GetByEmail(ctx, addr)
	switch {
	case errors.Is(err, person.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("credentials: look up email: %w", err)
	case holder.ID() != id:
		if s.taken != nil {
			s.taken.Add(ctx, 1)
		}
		return ErrEmailTaken
	}
	return nil
}

// cancelPending cancels the person's pending email-change request in the scope (an admin
// changed the email directly), if there is one.
func (s credentialStore) cancelPending(ctx context.Context, tenantID tenant.ID, id person.ID, by membership.ID, now time.Time) error {
	pending, err := s.requests.GetPendingForPerson(ctx, tenantID, id)
	if errors.Is(err, emailchange.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("credentials: pending request: %w", err)
	}
	return s.requests.UpdateByID(ctx, pending.TenantID(), pending.ID(), func(r *emailchange.Request) (bool, error) {
		return true, r.Cancel(emailchange.CancelEmailChanged, by, now)
	})
}

// applyPassword replaces the person's password with the temporary one's hash (rotating the
// stamp, forcing a change at the next sign-in, living until expiresAt, clearing the login
// lockout) and ends every refresh family.
func (s credentialStore) applyPassword(ctx context.Context, id person.ID, hash person.PasswordHash, by person.ID, expiresAt, now time.Time) error {
	err := s.persons.UpdateByID(ctx, id, func(p *person.Person) (bool, error) {
		return true, p.ResetPasswordByAdmin(hash, by, expiresAt, now)
	})
	if errors.Is(err, person.ErrNotFound) {
		return ErrPersonNotFound
	}
	if err != nil {
		return err
	}
	return revokeFamilies(ctx, s.families, id, "", revokeReasonPasswordReset, now)
}

// staffScope is a staff credential change (ADR 0078, the platform surface): decide lets
// the policy decide on the operator and on whether the target is LeadKart staff themself
// (an active member of the platform tenant), and answers the person's active memberships
// (read with a connection of their own, never inside the transaction); tx then runs the
// change in ONE platform-scope transaction (the person row, their families and any
// company's request row).
type staffScope struct {
	memberships membership.Repository
	uow         pg.UnitOfWork
}

func (s staffScope) tx(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.uow.WithinTx(ctx, pg.TxScopePlatform, fn)
}

func (s staffScope) decide(ctx context.Context, actor authority.Actor, id person.ID) ([]*membership.Membership, error) {
	if err := actor.MayManageCredentialsAsStaff(id, false); err != nil {
		return nil, err // refused whoever the target is: nothing is read
	}
	all, err := s.memberships.ListAllForPerson(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("credentials: list memberships: %w", err)
	}
	platform := actor.PlatformTenantID()
	if platform.IsZero() {
		platform = actor.TenantID()
	}
	var active []*membership.Membership
	isStaff := false
	for _, m := range all {
		if m.Status() != membership.StatusActive {
			continue
		}
		active = append(active, m)
		isStaff = isStaff || m.TenantID() == platform
	}
	if err := actor.MayManageCredentialsAsStaff(id, isStaff); err != nil {
		return nil, err
	}
	return active, nil
}

// ----- Temporary password ------------------------------------------------------

// temporaryPasswordAlphabets are the four classes a temporary password always carries,
// without the characters people misread when it is read out on a call (0 O o 1 l I | `)
// and without the chat markup characters (* _ ~ `): pasted into WhatsApp, a pair of them
// turns text bold, italic or struck through and the characters vanish (review ACR-M6).
var temporaryPasswordAlphabets = [...]string{
	"ABCDEFGHJKLMNPQRSTUVWXYZ",
	"abcdefghijkmnpqrstuvwxyz",
	"23456789",
	"!@#$%&?=+-",
}

// minTemporaryPasswordLength is the shortest temporary password: twelve characters drawn
// from all 66 and one from each class, about 88 bits.
const minTemporaryPasswordLength = 16

// newTemporaryPassword returns a crypto/rand password of max(16, minLength) characters with
// at least one of each class, so it meets every policy a tenant can set.
func newTemporaryPassword(minLength int) (string, error) {
	n := max(minTemporaryPasswordLength, minLength)
	all := strings.Join(temporaryPasswordAlphabets[:], "")
	out := make([]byte, n)
	for i := range out {
		from := all
		if i < len(temporaryPasswordAlphabets) {
			from = temporaryPasswordAlphabets[i] // one of each class first
		}
		c, err := randomIndex(len(from))
		if err != nil {
			return "", err
		}
		out[i] = from[c]
	}
	// Shuffle so the classes do not sit at fixed places (Fisher-Yates).
	for i := len(out) - 1; i > 0; i-- {
		j, err := randomIndex(i + 1)
		if err != nil {
			return "", err
		}
		out[i], out[j] = out[j], out[i]
	}
	return string(out), nil
}

func randomIndex(n int) (int, error) {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0, fmt.Errorf("credentials: random: %w", err)
	}
	return int(v.Int64()), nil
}
