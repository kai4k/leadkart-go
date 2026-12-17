package platformlead

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaskName is the name a company sees before it buys. The first word is masked to its first letter and "***" (a name of
// one word likewise); the words after it that are names too are masked the same way, up to the first business word or
// the last word, which stay whole: "Ramesh Medical Stores" is "R*** Medical Stores", "Shree Ganesh Pharma" is
// "S*** G*** Pharma". Symbols stand alone ("&"). An empty name stays empty.
func MaskName(name string) string {
	words := strings.Fields(name)
	if len(words) == 0 {
		return ""
	}
	if len(words) == 1 {
		return maskWord(words[0])
	}
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = w
		switch {
		case i == 0:
			out[i] = maskWord(w)
		case i < len(words)-1 && isNameWord(w) && !isBusinessWord(w) && isMasked(out[i-1]):
			out[i] = maskWord(w)
		}
	}
	return strings.Join(out, " ")
}

// isNameWord reports a word that begins with a letter and is capitalised: a name, not a symbol or a connective.
func isNameWord(w string) bool {
	r, _ := utf8.DecodeRuneInString(w)
	return unicode.IsLetter(r) && unicode.IsUpper(r)
}

func isMasked(w string) bool { return strings.HasSuffix(w, "***") }

// maskWord keeps the first letter and hides the rest; a word that is not a name (a symbol) stays as it is.
func maskWord(w string) string {
	r, _ := utf8.DecodeRuneInString(w)
	if !unicode.IsLetter(r) {
		return w
	}
	return string(r) + "***"
}

// MaskPincode keeps the first three digits of a six-digit pincode and hides the rest ("411001" is "411***"): the area, not
// the street. Anything that is not six digits is hidden whole.
func MaskPincode(pin string) string {
	pin = strings.TrimSpace(pin)
	if len(pin) != 6 || strings.Trim(pin, "0123456789") != "" {
		return "***"
	}
	return pin[:3] + "***"
}

// businessWords are the words of a trading name that describe the business, not the owner: they stay readable, and the
// run of masked name words ends at the first of them.
var businessWords = map[string]struct{}{
	"medical": {}, "medicals": {}, "stores": {}, "store": {}, "pharma": {}, "pharmacy": {}, "pharmaceuticals": {},
	"traders": {}, "trading": {}, "enterprises": {}, "distributors": {}, "distributor": {}, "agency": {}, "agencies": {},
	"healthcare": {}, "health": {}, "chemist": {}, "chemists": {}, "drug": {}, "drugs": {}, "company": {}, "co": {},
	"sons": {}, "brothers": {}, "associates": {}, "marketing": {}, "sales": {}, "corporation": {}, "hospital": {}, "clinic": {},
}

func isBusinessWord(w string) bool {
	_, ok := businessWords[strings.ToLower(strings.Trim(w, ".,"))]
	return ok
}
