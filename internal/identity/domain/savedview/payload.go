package savedview

import (
	"slices"
	"strings"

	"github.com/google/uuid"
)

// MaxPayloadBytes bounds a view's payload, as sent and as stored.
const MaxPayloadBytes = 8 << 10

// Lists is every list a view may be saved for, each with the keys its "page" member may hold
// (the filters the web keeps out of the URL because they name a person or a company).
type Lists map[string][]string

// Payload is a view's filters, sort, layout and columns as the caller decoded them. Page values
// are ids only, so a typed name or phone number is never stored there. JSON is the whole
// document as stored; the domain does not read it.
type Payload struct {
	Version int
	Layout  string
	Sort    string
	Page    map[string][]string
	JSON    []byte
}

func (p Payload) validate(pageKeys []string) error {
	if len(p.JSON) > MaxPayloadBytes {
		return ErrPayloadTooLarge
	}
	if p.Version != 1 || (p.Layout != "list" && p.Layout != "register") || !validSort(p.Sort) || len(p.JSON) == 0 {
		return ErrInvalidPayload
	}
	for key, values := range p.Page {
		if !slices.Contains(pageKeys, key) || slices.ContainsFunc(values, notCanonicalID) {
			return ErrInvalidPayload
		}
	}
	return nil
}

func validSort(s string) bool {
	if s == "" {
		return true
	}
	key, dir, ok := strings.Cut(s, ":")
	return ok && key != "" && (dir == "asc" || dir == "desc")
}

func notCanonicalID(s string) bool {
	id, err := uuid.Parse(s)
	return err != nil || id.String() != s
}
