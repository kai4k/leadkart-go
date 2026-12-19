package kind

import (
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
)

// ErrUnknown means no document of that kind exists.
var ErrUnknown = errors.New("kind: unknown document kind")

// Entry is how one kind of document is read and printed.
type Entry struct {
	Slug  Slug
	Title string
	// ReadPermission is what a caller holds to print it.
	ReadPermission string
	// LeadScope narrows it to the caller's leads; the zero value means the whole company.
	LeadScope leadscope.Perms
	// LabelsConfigurable means the company sets its copy labels.
	LabelsConfigurable bool
	// TakesPeriod means it is printed for a from/to period.
	TakesPeriod     bool
	Template        string
	TemplateVersion int
}

// Complete reports whether the entry says everything a print needs.
func (e Entry) Complete() bool {
	return e.Slug != "" && e.Title != "" && e.ReadPermission != "" && e.Template != "" && e.TemplateVersion > 0
}

// Registry is the printable kinds.
type Registry map[Slug]Entry

// Entry answers the kind a path segment names (ErrUnknown).
func (r Registry) Entry(segment string) (Entry, error) {
	e, ok := r[Slug(segment)]
	if !ok {
		return Entry{}, ErrUnknown
	}
	return e, nil
}

// Registered is the kinds this build prints.
func Registered() Registry { return Registry{} }
