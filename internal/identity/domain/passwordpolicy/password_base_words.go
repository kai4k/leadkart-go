package passwordpolicy

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Bases returns the forms a password is compared on when deciding whether it is a
// common one: the password lowercased and trimmed, then its BASES, the words a
// composition-passing password is built on with its decorations undone (review
// PSR-M2):
//
//   - the run of digits, symbols and spaces at the end removed (`Pharma@123`), and at
//     both ends (`@123Password`);
//   - common leetspeak undone (`P@ssw0rd1!`), '1' read as both 'i' and 'l';
//   - digits and symbols inside removed (`Pass@word1`); spaces are kept, so a
//     passphrase keeps its own shape;
//   - a word typed twice halved (`PasswordPassword1!`).
//
// The first form is the whole normalised password. A password with no letters has
// no bases.
func Bases(plaintext string) []string {
	p := strings.ToLower(strings.TrimSpace(plaintext))
	forms := []string{p}
	seen := map[string]bool{p: true}
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			forms = append(forms, s)
		}
	}
	for _, base := range []string{strings.TrimRightFunc(p, notLetter), strings.TrimFunc(p, notLetter)} {
		if base == "" {
			continue
		}
		variants := []string{base}
		if hasLeet(base) {
			variants = append(variants, unLeet(base)...)
		}
		for _, v := range variants {
			add(v)
			add(strings.TrimFunc(withoutDecorations(v), notLetter))
		}
	}
	for _, f := range forms[1:] {
		add(halfOfDoubled(f))
	}
	return forms
}

// BuiltOn reports whether the password is built on one of the words: one of its
// [Bases] (spaces removed) is a word, a part of one (split at anything that is not a
// letter, so an email gives its local part's names and its domain's), or two words
// run together (`AmanVerma1!`). NIST SP 800-63B §5.1.1.2 context-specific words: the
// callers pass the person's own email and names. Words and parts shorter than three
// letters are ignored, and a password that only contains a word is not refused.
func BuiltOn(plaintext string, words ...string) bool {
	known := map[string]bool{}
	var whole []string
	for _, w := range words {
		lw := strings.ToLower(strings.TrimSpace(w))
		if letters := onlyLetters(lw); utf8.RuneCountInString(letters) >= 3 {
			known[letters] = true
			whole = append(whole, letters)
		}
		for _, part := range strings.FieldsFunc(lw, notLetter) {
			if utf8.RuneCountInString(part) >= 3 {
				known[part] = true
			}
		}
	}
	for _, a := range whole {
		for _, b := range whole {
			if a != b {
				known[a+b] = true
			}
		}
	}
	if len(known) == 0 {
		return false
	}
	for _, b := range Bases(plaintext)[1:] {
		if known[strings.ReplaceAll(b, " ", "")] {
			return true
		}
	}
	return false
}

func notLetter(r rune) bool { return !unicode.IsLetter(r) }

// withoutDecorations removes the digits and symbols inside s, keeping letters and
// spaces.
func withoutDecorations(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsSpace(r) {
			return r
		}
		return -1
	}, s)
}

func onlyLetters(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) {
			return r
		}
		return -1
	}, s)
}

// halfOfDoubled returns w's first half when w is one word typed twice, else "".
func halfOfDoubled(w string) string {
	r := []rune(w)
	if len(r) < 6 || len(r)%2 != 0 || string(r[:len(r)/2]) != string(r[len(r)/2:]) {
		return ""
	}
	return string(r[:len(r)/2])
}

// leet maps the common leetspeak digits and symbols back to letters; '1' is tried as
// both 'i' and 'l'.
var leet = map[rune]rune{'@': 'a', '4': 'a', '0': 'o', '3': 'e', '$': 's', '5': 's', '7': 't', '!': 'i', '|': 'l', '8': 'b', '9': 'g'}

func hasLeet(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { _, ok := leet[r]; return ok || r == '1' })
}

// unLeet returns s with leetspeak undone, in its two readings of '1' (i and l).
func unLeet(s string) []string {
	var asI, asL strings.Builder
	for _, r := range s {
		switch {
		case r == '1':
			asI.WriteRune('i')
			asL.WriteRune('l')
		case leet[r] != 0:
			asI.WriteRune(leet[r])
			asL.WriteRune(leet[r])
		default:
			asI.WriteRune(r)
			asL.WriteRune(r)
		}
	}
	if asI.String() == asL.String() {
		return []string{asI.String()}
	}
	return []string{asI.String(), asL.String()}
}
