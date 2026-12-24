package membership

import (
	"fmt"
	"time"
)

// EmploymentType is how a member is engaged; "" is not recorded.
type EmploymentType string

// The employment types (chk_memberships_employment_type).
const (
	EmploymentFullTime EmploymentType = "full_time"
	EmploymentPartTime EmploymentType = "part_time"
	EmploymentContract EmploymentType = "contract"
	EmploymentIntern   EmploymentType = "intern"
)

// ParseEmploymentType reads the wire form; "" is not recorded.
func ParseEmploymentType(s string) (EmploymentType, error) {
	switch t := EmploymentType(s); t {
	case "", EmploymentFullTime, EmploymentPartTime, EmploymentContract, EmploymentIntern:
		return t, nil
	}
	return "", fmt.Errorf("%w: employment_type must be full_time, part_time, contract or intern", ErrInvalid)
}

// JoinedOn returns the day the member joined the company; zero until recorded.
func (m *Membership) JoinedOn() time.Time { return m.joinedOn }

// EmploymentType returns how the member is engaged; "" until recorded.
func (m *Membership) EmploymentType() EmploymentType { return m.employmentType }

// RecordEmployment records the joining date (zero clears it) and the employment type. A date before
// 1950 or more than a year ahead is a typing mistake. Idempotent.
func (m *Membership) RecordEmployment(joinedOn time.Time, t EmploymentType, now time.Time) error {
	if _, err := ParseEmploymentType(string(t)); err != nil {
		return err
	}
	if !joinedOn.IsZero() {
		y, mo, d := joinedOn.Date()
		joinedOn = time.Date(y, mo, d, 0, 0, 0, 0, time.UTC)
		if y < 1950 || joinedOn.After(now.UTC().AddDate(1, 0, 0)) {
			return fmt.Errorf("%w: joined_on must be between 1950 and one year from today", ErrInvalid)
		}
	}
	if joinedOn.Equal(m.joinedOn) && t == m.employmentType {
		return nil
	}
	m.joinedOn, m.employmentType = joinedOn, t
	m.recordEvent(m.profileUpdated(now))
	return nil
}
