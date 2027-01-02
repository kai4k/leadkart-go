package crmlead

import (
	"fmt"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// The bounds of a lead's tags and custom field values.
const (
	MaxTags             = 20
	MaxTagChars         = 40
	MaxCustomValueChars = 200
)

// NormalizeTags is the tags as stored: trimmed, lower case, each once, no empty one.
func NormalizeTags(tags []string) []string {
	var out []string
	for _, t := range tags {
		if t = strings.ToLower(strings.TrimSpace(t)); t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// mergeCustomFields is have with the fields of set written over it, as a new map; an empty value clears its field.
func mergeCustomFields(have, set map[string]string) map[string]string {
	out := make(map[string]string, len(have)+len(set))
	for id, v := range have {
		out[id] = v
	}
	for id, v := range set {
		if v = strings.TrimSpace(v); v == "" {
			delete(out, id)
		} else {
			out[id] = v
		}
	}
	return out
}

func validateLabels(p Profile) error {
	if len(p.Tags) > MaxTags {
		return fmt.Errorf("%w: a lead takes at most %d tags", ErrInvalid, MaxTags)
	}
	for _, t := range p.Tags {
		if err := textlimit.Chars("tags", t, MaxTagChars); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	for _, v := range p.CustomFields {
		if err := textlimit.Chars("custom_fields", v, MaxCustomValueChars); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	return nil
}
