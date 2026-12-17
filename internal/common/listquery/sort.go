package listquery

import (
	"fmt"
	"strings"
)

// Dir is a sort direction on the wire.
type Dir string

// The two directions.
const (
	Asc  Dir = "asc"
	Desc Dir = "desc"
)

// Sort is a sort key and its direction; the tiebreak is always id in the same direction.
type Sort struct {
	Key string
	Dir Dir
}

// String is the wire value, "key:dir": the cursor's Key and the value the list answers as `sort`.
func (s Sort) String() string { return s.Key + ":" + string(s.Dir) }

// Desc reports a descending walk.
func (s Sort) Desc() bool { return s.Dir == Desc }

// ParseSort reads the `sort` query value against the offered sorts: blank is the default (the first),
// a key alone is that key's first offered direction, "key:dir" must be offered as is. Anything else is
// `invalid_sort`, whose detail lists the offered values in the spec's order.
func (s ListSpec) ParseSort(raw string) (SortOption, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if len(s.Sorts) == 0 {
			return SortOption{}, nil
		}
		return s.Sorts[0], nil
	}
	key, dir, hasDir := strings.Cut(raw, ":")
	for _, o := range s.Sorts {
		if o.Sort.Key == key && (!hasDir || string(o.Sort.Dir) == dir) {
			return o, nil
		}
	}
	return SortOption{}, refuse(CodeInvalidSort, strings.Join(s.SortValues(), ", "))
}

// ParseSortFor is [ListSpec.ParseSort] for a view: a view in ViewSorts offers only its own sorts, its
// first the default; an offered sort the view excludes is `sort_not_offered`, naming the view. A value
// the list does not offer at all stays `invalid_sort`.
func (s ListSpec) ParseSortFor(view, raw string) (SortOption, error) {
	offered, narrowed := s.ViewSorts[view]
	if narrowed && strings.TrimSpace(raw) == "" && len(offered) > 0 {
		raw = offered[0]
	}
	o, err := s.ParseSort(raw)
	if err != nil || !narrowed {
		return o, err
	}
	for _, v := range offered {
		if v == o.Sort.String() {
			return o, nil
		}
	}
	return SortOption{}, refuse(CodeSortNotOffered, fmt.Sprintf("the %q view offers only %s", view, strings.Join(offered, ", ")))
}
