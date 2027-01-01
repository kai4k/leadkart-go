package savedview

import (
	"regexp"
	"slices"

	"github.com/google/uuid"
)

// MaxPayloadBytes bounds a view's payload, as sent and as stored.
const MaxPayloadBytes = 8 << 10

// Lists is every list a view may be saved for.
type Lists map[string]List

// List is what a saved view of one list may hold.
type List struct {
	// URL are the list's filters a view stores as URL parameters, each with the kind its values
	// must be: never typed text, personal data or a member id.
	URL map[string]ValueAccepter
	// PageKeys are the filters the web keeps out of the URL because they name a person or a
	// company; "page" holds them, as ids only.
	PageKeys []string
	// Sorts are the offered sorts ("key:dir").
	Sorts []string
	// Alertable lists can tell a view's owner about new matching rows.
	Alertable bool
}

// ValueAccepter is the kind of one URL parameter's values.
type ValueAccepter interface {
	Accepts(value string) bool
}

// Payload is a view's filters, sort, layout and columns as the caller decoded them. Page values
// are ids only, so a typed name or phone number is never stored there. JSON is the whole
// document as stored; the domain does not read it.
type Payload struct {
	Version int
	Layout  string
	Sort    string
	URL     map[string][]string
	Page    map[string][]string
	Columns []string
	JSON    []byte
}

func (p Payload) validate(list List) error {
	if len(p.JSON) > MaxPayloadBytes {
		return ErrPayloadTooLarge
	}
	if p.Version != 1 || (p.Layout != "list" && p.Layout != "register") || len(p.JSON) == 0 ||
		(p.Sort != "" && !slices.Contains(list.Sorts, p.Sort)) || !validColumns(p.Columns) {
		return ErrInvalidPayload
	}
	for key, values := range p.URL {
		kind, ok := list.URL[key]
		if !ok || slices.ContainsFunc(values, func(v string) bool { return !kind.Accepts(v) }) {
			return ErrInvalidPayload
		}
	}
	for key, values := range p.Page {
		if !slices.Contains(list.PageKeys, key) || slices.ContainsFunc(values, notCanonicalID) {
			return ErrInvalidPayload
		}
	}
	return nil
}

// columnRE is a column id: a short identifier, so no name or number is stored as one.
var columnRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,59}$`)

// maxColumns bounds a view's column list.
const maxColumns = 64

func validColumns(columns []string) bool {
	if len(columns) > maxColumns {
		return false
	}
	for i, c := range columns {
		if !columnRE.MatchString(c) || slices.Contains(columns[:i], c) {
			return false
		}
	}
	return true
}

func notCanonicalID(s string) bool {
	id, err := uuid.Parse(s)
	return err != nil || id.String() != s
}
