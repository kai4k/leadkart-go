// Package leadlicence holds the drug licences of a lead's firm.
package leadlicence

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/druglicence"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// MaxLicences is how many licences one lead may hold active.
const MaxLicences = 20

// ErrInvalid is returned for licences that break the rules.
var ErrInvalid = errors.New("leadlicence: invalid")

// Licence is one drug licence. A number imported from profile text has no forms and no dates until
// somebody fills them in; a nil ValidTo means the expiry is not known.
type Licence struct {
	Number    string
	Forms     []string
	ValidFrom *time.Time
	ValidTo   *time.Time
	Active    bool
}

func (l Licence) equal(o Licence) bool {
	return l.Number == o.Number && l.Active == o.Active && slices.Equal(l.Forms, o.Forms) &&
		sameDay(l.ValidFrom, o.ValidFrom) && sameDay(l.ValidTo, o.ValidTo)
}

func sameDay(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// ChangedEvent carries the lead's whole licence set after a change.
type ChangedEvent struct {
	TenantID tenancy.ID
	LeadID   crmlead.ID
	Licences []Licence
	At       time.Time
}

// Set is the aggregate root: every licence of one lead.
type Set struct {
	tenantID tenancy.ID
	leadID   crmlead.ID
	licences []Licence
	changed  []string
	events   []ChangedEvent
}

// NewSet is the set of a lead that has no licence yet.
func NewSet(tenantID tenancy.ID, leadID crmlead.ID) (*Set, error) {
	if tenantID.IsZero() || leadID.IsZero() {
		return nil, fmt.Errorf("%w: tenant and lead required", ErrInvalid)
	}
	return &Set{tenantID: tenantID, leadID: leadID}, nil
}

// UnmarshalFromDB rebuilds a stored set.
func UnmarshalFromDB(tenantID tenancy.ID, leadID crmlead.ID, licences []Licence) *Set {
	return &Set{tenantID: tenantID, leadID: leadID, licences: licences}
}

// TenantID returns the company.
func (s *Set) TenantID() tenancy.ID { return s.tenantID }

// LeadID returns the lead.
func (s *Set) LeadID() crmlead.ID { return s.leadID }

// Licences returns every licence, the deactivated ones included.
func (s *Set) Licences() []Licence { return slices.Clone(s.licences) }

// Changed returns the licences added or altered since the set was loaded.
func (s *Set) Changed() []Licence {
	var out []Licence
	for _, l := range s.licences {
		if slices.Contains(s.changed, l.Number) {
			out = append(out, l)
		}
	}
	return out
}

// PullEvents drains the events.
func (s *Set) PullEvents() []ChangedEvent {
	ev := s.events
	s.events = nil
	return ev
}

func checked(l Licence) (Licence, error) {
	n, err := druglicence.New(strings.ToUpper(strings.TrimSpace(l.Number)))
	if err != nil {
		return l, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	l.Number, l.Active = n.String(), true
	if len(l.Forms) > 0 {
		forms, err := druglicence.ParseForms(l.Forms)
		if err != nil {
			return l, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		l.Forms = make([]string, len(forms))
		for i, f := range forms {
			l.Forms[i] = string(f)
		}
	}
	if l.ValidFrom != nil {
		if _, err := druglicence.NewValidity(*l.ValidFrom, l.ValidTo); err != nil {
			return l, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	return l, nil
}

func (s *Set) put(l Licence) bool {
	i := slices.IndexFunc(s.licences, func(o Licence) bool { return o.Number == l.Number })
	switch {
	case i < 0:
		s.licences = append(s.licences, l)
	case s.licences[i].equal(l):
		return false
	default:
		s.licences[i] = l
	}
	s.changed = append(s.changed, l.Number)
	return true
}

func (s *Set) raise(at time.Time) {
	s.events = append(s.events, ChangedEvent{TenantID: s.tenantID, LeadID: s.leadID, Licences: s.Licences(), At: at})
}

// Replace makes active exactly these licences: a stored number not listed is deactivated, never removed.
func (s *Set) Replace(active []Licence, at time.Time) (bool, error) {
	if len(active) > MaxLicences {
		return false, fmt.Errorf("%w: at most %d licences", ErrInvalid, MaxLicences)
	}
	wanted := make([]Licence, 0, len(active))
	numbers := make([]string, 0, len(active))
	for _, l := range active {
		l, err := checked(l)
		if err != nil {
			return false, err
		}
		if slices.Contains(numbers, l.Number) {
			return false, fmt.Errorf("%w: %s listed twice", ErrInvalid, l.Number)
		}
		wanted, numbers = append(wanted, l), append(numbers, l.Number)
	}
	changed := false
	for _, l := range s.licences {
		if l.Active && !slices.Contains(numbers, l.Number) {
			l.Active = false
			changed = s.put(l) || changed
		}
	}
	for _, l := range wanted {
		changed = s.put(l) || changed
	}
	if changed {
		s.raise(at)
	}
	return changed, nil
}

// AddImported adds numbers written on the lead's profile that the set does not know yet, with no forms
// and no expiry. Text that is not a licence number is left on the profile.
func (s *Set) AddImported(numbers []string, at time.Time) bool {
	changed := false
	for _, raw := range numbers {
		l, err := checked(Licence{Number: raw, Forms: []string{}})
		if err != nil || len(s.licences) >= MaxLicences ||
			slices.ContainsFunc(s.licences, func(o Licence) bool { return o.Number == l.Number }) {
			continue
		}
		changed = s.put(l) || changed
	}
	if changed {
		s.raise(at)
	}
	return changed
}

// Repository persists licence sets.
type Repository interface {
	// UpdateByID loads the lead's set under a lock on the lead, applies update and stores what
	// changed with its event in one transaction. crmlead.ErrNotFound when there is no such lead.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, update func(*Set) (bool, error)) error
	ListByLead(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID) ([]Licence, error)
}
