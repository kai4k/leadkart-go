package listquery

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MaxValues is the most distinct values one multi-value filter takes.
const MaxValues = 25

// reads is the check every parser of s's query runs first: s is the registered instance (as for
// [ListSpec.ParseSortQuery]), and it declares each key the parser reads among its Filters. Either
// failure is the handler's, never the client's: [ErrSpecNotRegistered] or [ErrUndeclaredFilter], a
// 500, and a panic under tests naming the key, whether the query carries it or not, so a handler
// reading a filter its spec (and so its OpenAPI operation) does not declare fails its first test.
func (s *ListSpec) reads(keys ...string) error {
	if err := s.live(); err != nil {
		return err
	}
	for _, k := range keys {
		if !slices.Contains(s.Filters, k) {
			err := fmt.Errorf("%w: %q reads %q, which it does not declare among its filters", ErrUndeclaredFilter, s.Key, k)
			if strict() {
				panic(err.Error())
			}
			return err
		}
	}
	return nil
}

// Multi reads a multi-value filter given as repeated params (`k=a&k=b`): values are trimmed, blanks
// dropped and duplicates folded, in the order given. It answers nil when the filter is off (absent or
// only blanks), `too_many_values` past [MaxValues] distinct values, and `invalid_filter` naming the key
// for a value valid refuses. s declares key ([ListSpec.reads]).
func (s *ListSpec) Multi(q url.Values, key string, valid func(string) bool) ([]string, error) {
	if err := s.reads(key); err != nil {
		return nil, err
	}
	values, err := distinct(q, key)
	if err != nil {
		return nil, err
	}
	for _, v := range values {
		if !valid(v) {
			return nil, refuse(CodeInvalidFilter, fmt.Sprintf("%s: %q is not a value this list filters by", key, v))
		}
	}
	return values, nil
}

// distinct is the trimmed, non-blank, de-duplicated values of key, capped at MaxValues; nil when none.
func distinct(q url.Values, key string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, v := range q[key] {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		if len(out) == MaxValues {
			return nil, refuse(CodeTooManyValues, fmt.Sprintf("%s: at most %d values", key, MaxValues))
		}
		seen[v] = true
		out = append(out, v)
	}
	return out, nil
}

// single is key's one trimmed value ("" when absent or blank); ok is false when the key is repeated.
func single(q url.Values, key string) (string, bool) {
	vs := q[key]
	if len(vs) > 1 {
		return "", false
	}
	if len(vs) == 0 {
		return "", true
	}
	return strings.TrimSpace(vs[0]), true
}

// DateRange is an inclusive range of civil dates, each at UTC midnight; nil is an open end. The
// caller turns it into the half-open instants `[From 00:00, To+1 00:00)` on the company's
// business-day offset.
type DateRange struct{ From, To *time.Time }

// ParseDateRange reads `<field>_from` and `<field>_to` (`YYYY-MM-DD`, inclusive): `invalid_<field>_from`
// or `invalid_<field>_to` for a value that is not a calendar date (or a repeated key),
// `invalid_<field>_range` when to is before from. Blank is an open end. s declares both keys.
func (s *ListSpec) ParseDateRange(q url.Values, field string) (DateRange, error) {
	if err := s.reads(field+"_from", field+"_to"); err != nil {
		return DateRange{}, err
	}
	from, err := civilDate(q, field+"_from", FromCode(field))
	if err != nil {
		return DateRange{}, err
	}
	to, err := civilDate(q, field+"_to", ToCode(field))
	if err != nil {
		return DateRange{}, err
	}
	if from != nil && to != nil && to.Before(*from) {
		return DateRange{}, refuse(RangeCode(field), fmt.Sprintf("%s_to is before %s_from", field, field))
	}
	return DateRange{From: from, To: to}, nil
}

func civilDate(q url.Values, key, code string) (*time.Time, error) {
	raw, ok := single(q, key)
	if !ok {
		return nil, refuse(code, key+": one date")
	}
	if raw == "" {
		return nil, nil //nolint:nilnil // an open end of the range: no date and no refusal
	}
	d, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		return nil, refuse(code, key+": a calendar date YYYY-MM-DD")
	}
	return &d, nil
}

// AmountRange is an inclusive range of paise; nil is an open end.
type AmountRange struct{ Min, Max *int64 }

// ParseAmountRange reads `<field>_min` and `<field>_max` (non-negative paise integers, inclusive):
// `invalid_<field>_min` or `invalid_<field>_max` for anything else (or a repeated key),
// `invalid_<field>_range` when max is below min. Blank is an open end. s declares both keys.
func (s *ListSpec) ParseAmountRange(q url.Values, field string) (AmountRange, error) {
	if err := s.reads(field+"_min", field+"_max"); err != nil {
		return AmountRange{}, err
	}
	minV, err := paise(q, field+"_min", MinCode(field))
	if err != nil {
		return AmountRange{}, err
	}
	maxV, err := paise(q, field+"_max", MaxCode(field))
	if err != nil {
		return AmountRange{}, err
	}
	if minV != nil && maxV != nil && *maxV < *minV {
		return AmountRange{}, refuse(RangeCode(field), fmt.Sprintf("%s_max is below %s_min", field, field))
	}
	return AmountRange{Min: minV, Max: maxV}, nil
}

func paise(q url.Values, key, code string) (*int64, error) {
	raw, ok := single(q, key)
	if !ok {
		return nil, refuse(code, key+": one amount")
	}
	if raw == "" {
		return nil, nil //nolint:nilnil // an open end of the range: no amount and no refusal
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return nil, refuse(code, key+": a whole number of paise, zero or more")
		}
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, refuse(code, key+": a whole number of paise, zero or more")
	}
	return &n, nil
}

// Flag reads a flag filter: "true" is on; absent, blank and "false" are off; anything else (or a
// repeated key) is `invalid_filter`. s declares key.
func (s *ListSpec) Flag(q url.Values, key string) (bool, error) {
	if err := s.reads(key); err != nil {
		return false, err
	}
	raw, ok := single(q, key)
	switch {
	case !ok:
		return false, refuse(CodeInvalidFilter, key+": one value, true or false")
	case raw == "true":
		return true, nil
	case raw == "" || raw == "false":
		return false, nil
	}
	return false, refuse(CodeInvalidFilter, key+": true or false")
}

// OwnerQuery is an owner and team filter: canonical membership ids. Unassigned is `owner=none`, the
// pool, asked alone.
type OwnerQuery struct {
	Owners     []string
	Team       string
	Unassigned bool
}

// ownerNone is the `owner` value that asks for the unassigned pool.
const ownerNone = "none"

// Owners reads `owner` (repeated membership ids, or `none` alone) and `team` (one membership id).
// Ids are canonicalised (lower-case 8-4-4-4-12); duplicates fold. A value that is not an id, `none`
// beside another owner or a team, or a repeated `team` is `invalid_filter`; past [MaxValues] owners,
// `too_many_values`. Which members the caller may see is leadscope.Scope.Narrow's. s declares both
// `owner` and `team`.
func (s *ListSpec) Owners(q url.Values) (OwnerQuery, error) {
	if err := s.reads("owner", "team"); err != nil {
		return OwnerQuery{}, err
	}
	raw, err := distinct(q, "owner")
	if err != nil {
		return OwnerQuery{}, err
	}
	var out OwnerQuery
	if i := slices.Index(raw, ownerNone); i >= 0 {
		out.Unassigned = true
		raw = slices.Delete(raw, i, i+1)
	}
	if out.Owners, err = memberIDs(raw, "owner", "a member id, or none"); err != nil {
		return OwnerQuery{}, err
	}
	team, ok := single(q, "team")
	if !ok {
		return OwnerQuery{}, refuse(CodeInvalidFilter, "team: one member id")
	}
	if team != "" {
		if out.Team, ok = canonicalUUID(team); !ok {
			return OwnerQuery{}, refuse(CodeInvalidFilter, "team: a member id")
		}
	}
	if out.Unassigned && (len(out.Owners) > 0 || out.Team != "") {
		return OwnerQuery{}, refuse(CodeInvalidFilter, "owner: none is asked alone")
	}
	return out, nil
}

// Members reads a member filter (`assignee`, `requester`, `seller`, ...): repeated membership ids,
// trimmed, blanks dropped, canonicalised (lower-case 8-4-4-4-12) and folded, in the order given. It
// answers nil when the filter is off, `too_many_values` past [MaxValues] ids and `invalid_filter`
// naming the key for a value that is not an id. Which members the caller may see is
// leadscope.Scope.Narrow's.
// s declares key.
func (s *ListSpec) Members(q url.Values, key string) ([]string, error) {
	if err := s.reads(key); err != nil {
		return nil, err
	}
	raw, err := distinct(q, key)
	if err != nil {
		return nil, err
	}
	return memberIDs(raw, key, "a member id")
}

// memberIDs canonicalises raw ids, folding the ones that differ only in case; nil when none.
func memberIDs(raw []string, key, want string) ([]string, error) {
	var out []string
	for _, v := range raw {
		id, ok := canonicalUUID(v)
		if !ok {
			return nil, refuse(CodeInvalidFilter, key+": "+want)
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// canonicalUUID accepts only the 8-4-4-4-12 hex form (either case) and answers it lower-cased.
func canonicalUUID(s string) (string, bool) {
	if len(s) != 36 {
		return "", false
	}
	b := []byte(strings.ToLower(s))
	for i, c := range b {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return "", false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return "", false
			}
		}
	}
	return string(b), true
}
