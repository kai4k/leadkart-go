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

// ChangeMobile sets the member's mobile (raw as [ParseMobile] reads it; blank clears it). The same number
// again changes nothing. The change is part of the profile: it records ONE [ProfileUpdatedEvent] that
// states the whole profile, folded into the one a profile edit of the same command already recorded; on
// a member not stored yet it rides their [Registered] event instead (the batch insert drains nothing
// else). A number another current member holds is refused when it is stored ([ErrMobileTaken]).
func (m *Membership) ChangeMobile(raw string, now time.Time) error {
	mobile, err := ParseMobile(raw)
	if err != nil {
		return err
	}
	if mobile == m.mobile {
		return nil
	}
	m.mobile = mobile
	for i, e := range m.events {
		switch ev := e.(type) {
		case Registered:
			ev.Mobile = mobile
			m.events[i] = ev
			return nil
		case ProfileUpdatedEvent:
			ev.Mobile = mobile
			m.events[i] = ev
			return nil
		}
	}
	m.recordEvent(m.profileUpdated(now))
	return nil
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
		Mobile:        m.mobile,
		At:            now.UTC(),
	}
}
