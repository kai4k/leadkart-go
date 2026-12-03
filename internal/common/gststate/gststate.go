// Package gststate is the Indian GST state-code catalogue. Per the
// GST council's official allocation (https://gst.gov.in — section
// "State Codes for GSTIN").
//
// Used by:
//
//   - GSTIN validation cross-check (positions 1-2 of GSTIN MUST match
//     a known state code) — `internal/common/gst/` already does the
//     range check; this package adds the name resolution.
//   - Address VO + Pincode lookup — display the state name from the
//     2-digit code when a tenant declares an address.
//   - GSTR-1 export — invoice line items need the state name + 2-letter
//     alpha code (KA, MH, etc) for inter-state vs intra-state
//     determination.
//
// Catalogue is the OFFICIAL list as of 2026. Updates land in this
// file (rare — last addition was Ladakh in 2020). Six "special" codes
// 96+ cover "Other Territory" + central jurisdictions.
//
// It is also the one list a customer's state is picked from (GOR-I1): CRM stores a lead's state as
// one of the [Current] codes, and the sales documents take their place of supply from it. Two codes
// are kept for reading old GSTINs only ([State.Retired]): 25 (Daman and Diu, merged into 26 in
// 2020) and 28 (Andhra Pradesh before the 2014 division; the state files under 37).
package gststate

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// ErrInvalid is the sentinel returned by [ByCode] / [ByAlpha] when the
// supplied code / alpha is not in the catalogue.
var ErrInvalid = errors.New("gststate: invalid")

// State is one row in the catalogue.
type State struct {
	// GSTCode is the 2-digit GST state code (positions 1-2 of GSTIN).
	GSTCode string
	// Alpha is the 2-letter ISO 3166-2:IN code (KA, MH, DL, etc).
	Alpha string
	// Name is the canonical display name.
	Name string
	// IsUnionTerritory true when the entry is a Union Territory rather
	// than a State proper. Used by some reporting flows.
	IsUnionTerritory bool
	// Retired is a code GSTN no longer issues (merged or split): it is read on old GSTINs, never
	// picked as a place of supply.
	Retired bool
}

// catalogue is the full GST state list per gst.gov.in (frozen 2026).
// Codes 01-37 cover states + UTs; 38 is Ladakh; 96-99 are special
// jurisdictions (other territory + foreign + CG-jurisdiction).
//
//nolint:gochecknoglobals // catalogue is a read-only frozen table.
var catalogue = []State{
	{"01", "JK", "Jammu and Kashmir", true, false},
	{"02", "HP", "Himachal Pradesh", false, false},
	{"03", "PB", "Punjab", false, false},
	{"04", "CH", "Chandigarh", true, false},
	{"05", "UK", "Uttarakhand", false, false},
	{"06", "HR", "Haryana", false, false},
	{"07", "DL", "Delhi", true, false},
	{"08", "RJ", "Rajasthan", false, false},
	{"09", "UP", "Uttar Pradesh", false, false},
	{"10", "BR", "Bihar", false, false},
	{"11", "SK", "Sikkim", false, false},
	{"12", "AR", "Arunachal Pradesh", false, false},
	{"13", "NL", "Nagaland", false, false},
	{"14", "MN", "Manipur", false, false},
	{"15", "MZ", "Mizoram", false, false},
	{"16", "TR", "Tripura", false, false},
	{"17", "ML", "Meghalaya", false, false},
	{"18", "AS", "Assam", false, false},
	{"19", "WB", "West Bengal", false, false},
	{"20", "JH", "Jharkhand", false, false},
	{"21", "OR", "Odisha", false, false},
	{"22", "CT", "Chhattisgarh", false, false},
	{"23", "MP", "Madhya Pradesh", false, false},
	{"24", "GJ", "Gujarat", false, false},
	{"25", "DD", "Daman and Diu (before the 2020 merger)", true, true},
	{"26", "DN", "Dadra and Nagar Haveli and Daman and Diu", true, false},
	{"27", "MH", "Maharashtra", false, false},
	{"28", "AP", "Andhra Pradesh (before the 2014 division)", false, true},
	{"29", "KA", "Karnataka", false, false},
	{"30", "GA", "Goa", false, false},
	{"31", "LD", "Lakshadweep", true, false},
	{"32", "KL", "Kerala", false, false},
	{"33", "TN", "Tamil Nadu", false, false},
	{"34", "PY", "Puducherry", true, false},
	{"35", "AN", "Andaman and Nicobar Islands", true, false},
	{"36", "TG", "Telangana", false, false},
	{"37", "AD", "Andhra Pradesh", false, false},
	{"38", "LA", "Ladakh", true, false},
	{"97", "OT", "Other Territory", true, false},
}

// ByCode returns the State for the supplied 2-digit GST code, or
// [ErrInvalid] when unknown. Accepts both zero-padded ("07") + bare
// numeric ("7") for caller flexibility.
func ByCode(raw string) (State, error) {
	c := strings.TrimSpace(raw)
	if len(c) == 1 {
		c = "0" + c
	}
	if len(c) != 2 {
		return State{}, fmt.Errorf("%w: code %q must be 2 digits", ErrInvalid, raw)
	}
	for _, s := range catalogue {
		if s.GSTCode == c {
			return s, nil
		}
	}
	return State{}, fmt.Errorf("%w: code %q not in catalogue", ErrInvalid, raw)
}

// ByAlpha returns the State for the supplied 2-letter ISO alpha code
// (KA, MH, etc). Case-insensitive.
func ByAlpha(raw string) (State, error) {
	a := strings.ToUpper(strings.TrimSpace(raw))
	if len(a) != 2 {
		return State{}, fmt.Errorf("%w: alpha %q must be 2 letters", ErrInvalid, raw)
	}
	for _, s := range catalogue {
		if s.Alpha == a {
			return s, nil
		}
	}
	return State{}, fmt.Errorf("%w: alpha %q not in catalogue", ErrInvalid, raw)
}

// ByName returns the State whose canonical name case-insensitively
// equals the input. Useful when the source data is the display name
// (e.g. pincode lookup table) rather than a code.
func ByName(raw string) (State, error) {
	n := strings.TrimSpace(raw)
	if n == "" {
		return State{}, fmt.Errorf("%w: name empty", ErrInvalid)
	}
	for _, s := range catalogue {
		if strings.EqualFold(s.Name, n) {
			return s, nil
		}
	}
	return State{}, fmt.Errorf("%w: name %q not in catalogue", ErrInvalid, raw)
}

// All returns a defensive copy of the catalogue — useful for HTTP
// reference-data endpoints + admin dropdown menus. Ordered by GSTCode.
func All() []State {
	out := make([]State, len(catalogue))
	copy(out, catalogue)
	return out
}

// IsKnownCode reports whether the supplied code exists in the
// catalogue. Convenience for boundary checks that don't need the
// resolved row.
func IsKnownCode(raw string) bool {
	_, err := ByCode(raw)
	return err == nil
}

// Current returns the states and union territories a supply can be made to today: the catalogue
// without its [State.Retired] codes, ordered by GSTCode. It is the list a customer's state is picked
// from.
func Current() []State {
	out := make([]State, 0, len(catalogue))
	for _, s := range catalogue {
		if !s.Retired {
			out = append(out, s)
		}
	}
	return out
}

// CurrentByCode returns the current state whose GST code is exactly code (two digits, as stored);
// [ErrInvalid] for anything else, a retired code included.
func CurrentByCode(code string) (State, error) {
	for _, s := range catalogue {
		if s.GSTCode == code && !s.Retired {
			return s, nil
		}
	}
	return State{}, fmt.Errorf("%w: %q is not the GST code of a current state or union territory", ErrInvalid, code)
}

// IsCurrentCode reports whether code is exactly the GST code of a current state or union territory.
func IsCurrentCode(code string) bool {
	_, err := CurrentByCode(code)
	return err == nil
}

// otherNames are the former and alternate names people still type for a current state, keyed as
// [textKey] reads them. Names only: no misspelling is guessed.
var otherNames = map[string]string{ //nolint:gochecknoglobals // a read-only table, like the catalogue
	textKey("Orissa"):                              "21",
	textKey("Pondicherry"):                         "34",
	textKey("Uttaranchal"):                         "05",
	textKey("Dadra and Nagar Haveli"):              "26",
	textKey("Daman and Diu"):                       "26",
	textKey("J&K"):                                 "01",
	textKey("NCT of Delhi"):                        "07",
	textKey("National Capital Territory of Delhi"): "07",
	textKey("New Delhi"):                           "07",
}

// textKey is the form a state's text is compared in: letters and digits only, lower case, '&' read as
// "and"; spacing and punctuation do not count ("Jammu & Kashmir", "jammu  and kashmir" and
// "Jammu-and-Kashmir" are one key).
func textKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.ReplaceAll(s, "&", " and ")) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Resolve reads a state as a person typed it (the Platform lead form: its GST code "29", its alpha
// code "KA", its name "Karnataka" or a common former or alternate name such as "Orissa" or "New
// Delhi") as a current state. Spacing, case, '&' and punctuation do not matter ([textKey]); a
// misspelt or unknown name, a bare digit or a retired code resolves to nothing (no guess).
func Resolve(typed string) (State, bool) {
	key := textKey(typed)
	if key == "" {
		return State{}, false
	}
	if code, ok := otherNames[key]; ok {
		s, err := CurrentByCode(code)
		return s, err == nil
	}
	for _, s := range catalogue {
		if s.Retired {
			continue
		}
		if key == s.GSTCode || key == strings.ToLower(s.Alpha) || key == textKey(s.Name) {
			return s, true
		}
	}
	return State{}, false
}

// AllCodes returns the sorted list of all GST codes in the catalogue —
// useful for table-driven tests + boundary assertions.
func AllCodes() []string {
	out := make([]string, 0, len(catalogue))
	for _, s := range catalogue {
		out = append(out, s.GSTCode)
	}
	slices.Sort(out)
	return out
}
