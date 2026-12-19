package completeness

import (
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/errs"
)

// The codes of a [Note]: why an import dropped a value.
const (
	NoteInvalid           = "invalid"
	NoteTooLong           = "too_long"
	NoteInvalidCharacters = "invalid_characters"
	// NoteNotApplicable: the row's kind has no such value (an on-account entry's due date or bill amount).
	NoteNotApplicable = "not_applicable"
)

// ErrAlreadySet is a fill of a field the record already has: a fill sets a missing field, it
// never changes or clears one (owner Ruling 19: fill-only fields keep today's immutability).
// Every [*AlreadySetError] matches it.
var ErrAlreadySet = errs.New(errs.KindConflict, "completeness", "field already set")

// AlreadySetError names the fields of a record a fill found already set (with another value).
type AlreadySetError struct {
	Kind   Kind
	Fields []string
}

func (e *AlreadySetError) Error() string {
	return string(e.Kind) + ": " + ErrAlreadySet.Error() + ": " + strings.Join(e.Fields, ", ")
}

// Unwrap makes errors.Is(err, ErrAlreadySet) and the error's kind (conflict) match.
func (e *AlreadySetError) Unwrap() error { return ErrAlreadySet }

// ErrNotSet is a correction of a field the record does not have: a correction changes a saved
// value, a blank one is filled. Every [*NotSetError] matches it.
var ErrNotSet = errs.New(errs.KindConflict, "completeness", "field not set")

// NotSetError names the fields of a record a correction found blank.
type NotSetError struct {
	Kind   Kind
	Fields []string
}

func (e *NotSetError) Error() string {
	return string(e.Kind) + ": " + ErrNotSet.Error() + ": " + strings.Join(e.Fields, ", ")
}

// Unwrap makes errors.Is(err, ErrNotSet) and the error's kind (conflict) match.
func (e *NotSetError) Unwrap() error { return ErrNotSet }

// ErrAuthor is an imported record without exactly one author.
var ErrAuthor = errors.New("completeness: an imported record has exactly one author, a member or an operator person")

// CheckAuthor is the one rule of who imported a record (ADR 0080, preflight H1): a member of the
// company (membershipID, a UUID) or LeadKart staff inside operator scope (operator, the person),
// exactly one of the two. A violation matches [ErrAuthor].
func CheckAuthor(membershipID string, operator uuid.UUID) error {
	switch {
	case (membershipID == "") == (operator == uuid.Nil):
		return fmt.Errorf("%w: got member %q and operator %s", ErrAuthor, membershipID, operator)
	case membershipID != "":
		if _, err := uuid.Parse(membershipID); err != nil {
			return fmt.Errorf("%w: member %q is not a uuid", ErrAuthor, membershipID)
		}
	}
	return nil
}
