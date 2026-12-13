package membership

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/phone"
)

// ErrMobileInvalid is a mobile that is no Indian mobile number (wrapped with [ErrInvalid]): the port
// answers it under the field `mobile`.
var ErrMobileInvalid = errors.New("membership: mobile is not an Indian mobile number")

// ErrMobileTaken is a mobile another member of the company who has not left holds already (the
// repository maps the partial unique index uq_memberships_tenant_mobile to it): one owner mobile names
// one member (owner decision 2026-12-14, lane OW).
var ErrMobileTaken = errs.New(errs.KindConflict, "membership", "another member of the company has this mobile")

// ParseMobile reads a member's mobile as a person types it, by the rule lead phones keep
// (phone.ParseIndianMobile: +91, then 6 to 9, then nine digits; spaces, hyphens, a country prefix or
// a trunk 0 read off) and answers its E.164 form. Blank is no mobile (""). Anything else is
// [ErrMobileInvalid].
func ParseMobile(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	n, ok := phone.ParseIndianMobile(s)
	if !ok {
		return "", fmt.Errorf("%w: %w", ErrInvalid, ErrMobileInvalid)
	}
	return n.String(), nil
}

// Mobile returns the member's mobile in E.164 form; "" when they have none. A member who left keeps it
// on record, though it names them no longer (the unique index and every lookup skip leavers).
func (m *Membership) Mobile() string { return m.mobile }

// MobileSetByAdmin reports whether the member's mobile was set, or last endorsed, by an admin: someone at
// the Administrator tier, a super user or LeadKart staff in the company, the team import, or whoever
// created the member with it. Only such a number names the member as the owner of imported customers
// (lane OW round 1, review I-2); a number the member set themself is kept, but moves nothing. False
// without a mobile.
func (m *Membership) MobileSetByAdmin() bool { return m.mobileSetByAdmin }

// ChangeMobile sets the member's mobile as an admin (raw as [ParseMobile] reads it; blank clears it); the
// caller has decided the actor is admin-equivalent (authority.Actor.MaySetMobile). The number is then
// admin-set ([Membership.MobileSetByAdmin]). The same number again changes nothing, unless the member set
// it themself: an admin re-saving it endorses it. A number another current member holds is refused when it
// is stored ([ErrMobileTaken]).
func (m *Membership) ChangeMobile(raw string, now time.Time) error {
	mobile, err := ParseMobile(raw)
	if err != nil {
		return err
	}
	byAdmin := mobile != ""
	if mobile == m.mobile && byAdmin == m.mobileSetByAdmin {
		return nil
	}
	if !m.foldMobile(mobile, byAdmin) {
		m.recordEvent(m.mobileUpdated(byAdmin, now))
	}
	return nil
}

// ChangeOwnMobile sets the member's mobile as the member themself, below the Administrator tier: the number
// is kept but not admin-set, so it names them the owner of nothing. The same number again changes nothing
// and keeps an admin's endorsement.
func (m *Membership) ChangeOwnMobile(raw string, now time.Time) error {
	mobile, err := ParseMobile(raw)
	if err != nil {
		return err
	}
	if mobile == m.mobile {
		return nil
	}
	if !m.foldMobile(mobile, false) {
		m.recordEvent(m.mobileUpdated(false, now))
	}
	return nil
}

// foldMobile stores the number and who set it. The change is part of the profile: it is ONE
// [ProfileUpdatedEvent] saying the mobile changed and whether an admin set it (never the number). It folds
// into the one a profile edit of the same command already recorded, and on a member not stored yet it rides
// their [Registered] event (the batch insert drains nothing else): foldMobile answers whether it did, and
// the caller records [Membership.mobileUpdated] otherwise.
func (m *Membership) foldMobile(mobile string, byAdmin bool) bool {
	m.mobile, m.mobileSetByAdmin = mobile, byAdmin
	for i, e := range m.events {
		switch ev := e.(type) {
		case Registered:
			return true
		case ProfileUpdatedEvent:
			ev.MobileChanged, ev.MobileSetByAdmin = true, byAdmin
			m.events[i] = ev
			return true
		}
	}
	return false
}

// mobileUpdated is the [ProfileUpdatedEvent] of a mobile change alone.
func (m *Membership) mobileUpdated(byAdmin bool, now time.Time) ProfileUpdatedEvent {
	ev := m.profileUpdated(now)
	ev.MobileChanged, ev.MobileSetByAdmin = true, byAdmin
	return ev
}

// profileUpdated is the [ProfileUpdatedEvent] of the member's profile as it is now.
func (m *Membership) profileUpdated(now time.Time) ProfileUpdatedEvent {
	return ProfileUpdatedEvent{
		MembershipID:  m.id,
		PersonID:      m.personID,
		TenantID:      m.tenantID,
		Designation:   m.designation,
		Department:    m.department,
		StatusMessage: m.statusMessage,
		At:            now.UTC(),
	}
}

// MobileHolder is the current member who holds a mobile ([Repository.ListCurrentByMobiles]) and whether the
// number is admin-set.
type MobileHolder struct {
	ID         ID
	SetByAdmin bool
}
