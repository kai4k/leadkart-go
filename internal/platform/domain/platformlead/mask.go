package platformlead

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaskName is the name a company sees before it buys: every word keeps its first letter and "***", except the words of a
// closed list of trade words (design call 9), which stay whole so the trade is readable: "Ramesh Sharma" is "R*** S***",
// "Ramesh Medical Stores" is "R*** Medical Stores". A word is a trade word whatever its case or position. A word of
// symbols only ("&") stays as it is. Words are split on any run of spaces, so spacing never shows. An empty name stays
// empty.
func MaskName(name string) string {
	words := strings.Fields(name)
	for i, w := range words {
		words[i] = maskWord(w)
	}
	return strings.Join(words, " ")
}

// maskWord keeps the first character of a word and hides the rest; a trade word, or a word with no letter or digit in
// it, stays as it is.
func maskWord(w string) string {
	if isTradeWord(w) || !strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
		return w
	}
	r, _ := utf8.DecodeRuneInString(w)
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

// tradeWords is the spec's closed list of words that describe the business and not its owner (design call 9, exactly):
// they stay readable. Nothing else is kept, whatever its case or place in the name.
var tradeWords = map[string]struct{}{
	"medical": {}, "medicals": {}, "pharma": {}, "pharmacy": {}, "chemist": {}, "chemists": {}, "stores": {}, "store": {},
	"agency": {}, "agencies": {}, "distributors": {}, "traders": {}, "enterprises": {}, "healthcare": {}, "drug": {},
	"drugs": {}, "house": {}, "hall": {}, "and": {}, "&": {},
}

func isTradeWord(w string) bool {
	_, ok := tradeWords[strings.ToLower(strings.Trim(w, ".,"))]
	return ok
}
