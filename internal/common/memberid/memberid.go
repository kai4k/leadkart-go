// Package memberid is the Membership primary key as the other modules name it: the one identity
// type they share (ADR 0051), so no module imports Identity's membership domain for an id.
package memberid

// ID is the Membership primary key (UUIDv7). A wrapper type prevents an accidental swap with
// other domain ID types.
type ID string

// IsZero reports whether the ID is unset.
func (i ID) IsZero() bool { return i == "" }

// String returns the underlying UUID string.
func (i ID) String() string { return string(i) }
