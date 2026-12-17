package listquery

import (
	"fmt"
	"net/url"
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

// parseSort reads the `sort` query value against the offered sorts: blank is the default (the first),
// a key alone is that key's first offered direction, "key:dir" must be offered as is. Anything else is
// `invalid_sort`, whose detail lists the offered values in the spec's order.
func (s *ListSpec) parseSort(raw string) (SortOption, error) {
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

// parseSortFor is parseSort for a view: a view in ViewSorts offers only its own sorts, its
// first the default, and a key alone is the view's first direction of that key; an offered sort the
// view excludes is `sort_not_offered`, naming the view. A value the list does not offer at all stays
// `invalid_sort`.
func (s *ListSpec) parseSortFor(view, raw string) (SortOption, error) {
	offered, narrowed := s.ViewSorts[view]
	if narrowed {
		raw = viewValue(offered, strings.TrimSpace(raw))
	}
	o, err := s.parseSort(raw)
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

// viewValue resolves raw against a view's offered values: blank is the view's first, a key alone the
// view's first value of that key; anything else (a full value, a key the view does not offer) is
// left for parseSort and the view check to judge.
func viewValue(offered []string, raw string) string {
	if raw == "" {
		if len(offered) > 0 {
			return offered[0]
		}
		return raw
	}
	if strings.Contains(raw, ":") {
		return raw
	}
	for _, v := range offered {
		if key, _, _ := strings.Cut(v, ":"); key == raw {
			return v
		}
	}
	return raw
}

// ParseSortQuery reads a list's `sort` parameter, once, against the offered sorts: absent or blank is
// the default (the first), a key alone is that key's first offered direction, "key:dir" must be
// offered as is. Anything else, and a repeated `sort` (never silently its first value), is
// `invalid_sort`, whose detail lists the offered values in the spec's order. It is the only entry: a
// handler never parses a raw string (ADR 00NN §1). s must be the registered instance ([Seal]): any other
// spec is [ErrSpecNotRegistered], a 500 (a panic under tests).
func (s *ListSpec) ParseSortQuery(q url.Values) (SortOption, error) {
	if err := s.live(); err != nil {
		return SortOption{}, err
	}
	raw, err := s.sortParam(q)
	if err != nil {
		return SortOption{}, err
	}
	return s.parseSort(raw)
}

// ParseSortQueryFor is [ListSpec.ParseSortQuery] for a view: a view in ViewSorts offers only its own
// sorts, its first the default, and a key alone is the view's first direction of that key; an offered
// sort the view excludes is `sort_not_offered`, naming the view. A value the list does not offer at
// all stays `invalid_sort`. s must be the registered instance, as for ParseSortQuery.
func (s *ListSpec) ParseSortQueryFor(view string, q url.Values) (SortOption, error) {
	if err := s.live(); err != nil {
		return SortOption{}, err
	}
	raw, err := s.sortParam(q)
	if err != nil {
		return SortOption{}, err
	}
	return s.parseSortFor(view, raw)
}

func (s *ListSpec) sortParam(q url.Values) (string, error) {
	raw, ok := single(q, "sort")
	if !ok {
		return "", refuse(CodeInvalidSort, strings.Join(s.SortValues(), ", "))
	}
	return raw, nil
}
