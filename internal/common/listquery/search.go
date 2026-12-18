package listquery

import (
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"
)

// PrefixQuery reads a prefix search from the list's query key (`q`), once (a repeated key is
// `invalid_filter`): trimmed, its length counted in characters. Blank is off (""). Fewer than minLen
// characters is `search_query_too_short`, more than maxLen `search_query_too_long`. Lower- or
// upper-casing it for the stored key it ranges over is the caller's. s declares key.
func (s *ListSpec) PrefixQuery(query url.Values, key string, minLen, maxLen int) (string, error) {
	raw, err := s.search(query, key)
	if err != nil {
		return "", err
	}
	return prefixQuery(raw, minLen, maxLen)
}

// search is the one trimmed value of a search key s declares.
func (s *ListSpec) search(query url.Values, key string) (string, error) {
	if err := s.reads(key); err != nil {
		return "", err
	}
	raw, ok := single(query, key)
	if !ok {
		return "", refuse(CodeInvalidFilter, key+": one search")
	}
	return raw, nil
}

func prefixQuery(raw string, minLen, maxLen int) (string, error) {
	q := strings.TrimSpace(raw)
	if q == "" {
		return "", nil
	}
	switch n := utf8.RuneCountInString(q); {
	case n < minLen:
		return "", refuse(CodeSearchQueryTooShort, fmt.Sprintf("search at least %d characters", minLen))
	case n > maxLen:
		return "", refuse(CodeSearchQueryTooLong, fmt.Sprintf("search at most %d characters", maxLen))
	}
	return q, nil
}

// Phone is a phone search over the 10 national digits (`right(phone_e164, 10)`): Exact for all 10,
// a prefix for 4 to 9. The zero Phone is off.
type Phone struct {
	Digits string
	Exact  bool
}

// indiaCode is the one country code a phone search takes.
const indiaCode = "+91"

// The national number's length and the shortest prefix searched.
const (
	nationalDigits = 10
	minPhoneDigits = 4
)

// PhoneQuery reads a phone search as typed: spaces, hyphens and brackets are ignored, a leading
// `+91` (or `91` before ten digits) and one leading trunk `0` are dropped. Ten digits are an exact
// match, 4 to 9 a prefix, fewer `phone_query_too_short` (so is a `+`, `+9`, `+91` or `0` typed so far:
// a search-as-you-type box passes through them); letters, another country code or more than ten
// digits are `invalid_filter`. Blank is off. It reads the list's query key (`phone`), once (a repeated key
// is `invalid_filter`); s declares key.
func (s *ListSpec) PhoneQuery(query url.Values, key string) (Phone, error) {
	raw, err := s.search(query, key)
	if err != nil {
		return Phone{}, err
	}
	return phoneQuery(raw)
}

func phoneQuery(raw string) (Phone, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Phone{}, nil
	}
	international := strings.HasPrefix(s, "+")
	if international {
		if len(s) <= len(indiaCode) && indiaCode[:len(s)] == s { // "+", "+9", "+91": the code typed so far
			return Phone{}, refuse(CodePhoneQueryTooShort, fmt.Sprintf("phone: at least %d digits", minPhoneDigits))
		}
		if !strings.HasPrefix(s, indiaCode) {
			return Phone{}, refuse(CodeInvalidFilter, "phone: an Indian number")
		}
		s = s[len(indiaCode):]
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '(' || r == ')':
		default:
			return Phone{}, refuse(CodeInvalidFilter, "phone: digits only")
		}
	}
	d := b.String()
	switch {
	case !international && len(d) == nationalDigits+2 && strings.HasPrefix(d, "91"):
		d = d[2:]
	case strings.HasPrefix(d, "0"):
		d = d[1:]
	}
	switch {
	case len(d) > nationalDigits:
		return Phone{}, refuse(CodeInvalidFilter, "phone: a 10-digit Indian number or its first digits")
	case len(d) < minPhoneDigits: // none yet included: "+91" or "0" typed so far
		return Phone{}, refuse(CodePhoneQueryTooShort, fmt.Sprintf("phone: at least %d digits", minPhoneDigits))
	}
	return Phone{Digits: d, Exact: len(d) == nationalDigits}, nil
}

// ParsePhone reads one typed phone search the way [ListSpec.PhoneQuery] reads its query key: for a caller that
// holds the text, not a request (a directory search for another module).
func ParsePhone(raw string) (Phone, error) { return phoneQuery(raw) }
