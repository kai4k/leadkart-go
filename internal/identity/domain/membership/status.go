package membership

import "fmt"

// Status enumerates the Membership lifecycle states (ADR 0079).
//
//	Active ──SwitchOff──▶ Inactive ──Activate──▶ Active
//	Active | Inactive ──MarkLeft──▶ Left ──Reactivate──▶ Active
//
// There is NO Pending state: an admin creates a Membership Active and an import creates
// it Inactive; the verification flow happens at the Person/Email layer upstream.
type Status int

const (
	// StatusUnknown is the zero value — never persisted.
	StatusUnknown Status = iota
	// StatusActive — operating normally; may sign in.
	StatusActive
	// StatusInactive — switched off: still with the company (keeps manager links, reports,
	// leads, tasks and reminders), cannot sign in. Back via Activate.
	StatusInactive
	// StatusLeft — an ex-employee: their work was handed over. Back via Reactivate.
	StatusLeft
)

// String returns the snake_case form for log + DB serialisation.
func (s Status) String() string {
	switch s {
	case StatusActive:
		return "active"
	case StatusInactive:
		return "inactive"
	case StatusLeft:
		return "left"
	default:
		return "unknown"
	}
}

// IsCurrent reports whether the member is still with the company: Active or Inactive.
func (s Status) IsCurrent() bool { return s == StatusActive || s == StatusInactive }

// ParseStatus decodes the snake_case form back into a Status.
func ParseStatus(s string) (Status, error) {
	switch s {
	case "active":
		return StatusActive, nil
	case "inactive":
		return StatusInactive, nil
	case "left":
		return StatusLeft, nil
	default:
		return StatusUnknown, fmt.Errorf("%w: unknown status %q", ErrInvalid, s)
	}
}
