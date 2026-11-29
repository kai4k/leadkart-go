// passwordpolicy_offline_list.go — bundled [passwordpolicy.Checker]
// backed by a hard-coded weak-password set (ADR 0051, Wave 9.1a).
// Production deployments can swap in an HIBP k-anonymity checker at
// composition time via the same interface.

package adapters

import (
	"context"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
)

// OfflinePasswordList implements [passwordpolicy.Checker] using a
// hard-coded set of common weak passwords and base words. Lookups are O(1) and
// case-insensitive; no network dependency. Source: OWASP Auth Cheat Sheet
// 2025, NIST SP 800-63B §5.1.1.2, and credential-stuffing datasets.
//
// A password is breached when, lowercased and trimmed, it is in the set, or when its
// BASE is: the password with the trailing run of digits, symbols and spaces removed and
// common leetspeak undone (`Pharma@123` → `pharma`, `P@ssw0rd1!` → `password`), or a
// base made of one repeated character or a run of the alphabet or the keyboard row
// (`Aaaaaaa1!`, `Abcdefg1!`). These are the composition-passing passwords a password
// spray tries first (the per-person sign-in limit leaves spraying unbounded per address,
// ADR 0068 D11 addendum 2). The rule matches the whole password, so a passphrase that
// merely contains a common word is not refused.
type OfflinePasswordList struct {
	set map[string]struct{}
}

// NewOfflinePasswordList constructs the default offline checker.
func NewOfflinePasswordList() *OfflinePasswordList {
	set := defaultBreachedSet()
	for _, w := range commonBaseWords() {
		set[normalisePassword(w)] = struct{}{}
	}
	return &OfflinePasswordList{set: set}
}

// NewOfflinePasswordListWith constructs an OfflinePasswordList from the
// supplied seed (for tests). Inputs are lowercased and trimmed; empty
// strings are silently skipped.
func NewOfflinePasswordListWith(passwords []string) *OfflinePasswordList {
	set := make(map[string]struct{}, len(passwords))
	for _, p := range passwords {
		k := normalisePassword(p)
		if k == "" {
			continue
		}
		set[k] = struct{}{}
	}
	return &OfflinePasswordList{set: set}
}

var _ passwordpolicy.Checker = (*OfflinePasswordList)(nil)

// IsBreached reports whether plaintext (after case-fold + trim) is in the offline set,
// or its base is (see [OfflinePasswordList]).
func (c *OfflinePasswordList) IsBreached(_ context.Context, plaintext string) (bool, error) {
	if c == nil {
		return false, errors.New("passwordpolicy: OfflinePasswordList is nil")
	}
	p := normalisePassword(plaintext)
	if _, breached := c.set[p]; breached {
		return true, nil
	}
	base := strings.TrimRightFunc(p, func(r rune) bool { return !unicode.IsLetter(r) })
	if base == "" || base == p && !hasLeet(base) {
		// Nothing to strip and nothing to undo: the exact lookup above decided. (An
		// all-digit or all-symbol password is held by the list and the policy.)
		return isRunOrRepeat(base) && base != "", nil
	}
	for _, candidate := range unLeet(base) {
		if _, breached := c.set[candidate]; breached || isRunOrRepeat(candidate) {
			return true, nil
		}
	}
	return false, nil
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

// isRunOrRepeat reports a base of at least three letters that is one repeated
// character or a run of the alphabet or of a keyboard row, forwards or backwards.
func isRunOrRepeat(s string) bool {
	if utf8.RuneCountInString(s) < 3 {
		return false
	}
	if strings.Count(s, s[:1]) == len(s) {
		return true
	}
	for _, run := range []string{"abcdefghijklmnopqrstuvwxyz", "qwertyuiop", "asdfghjkl", "zxcvbnm"} {
		if strings.Contains(run, s) || strings.Contains(reverse(run), s) {
			return true
		}
	}
	return false
}

func reverse(s string) string {
	r := []rune(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}

// Size returns the number of entries — useful for /health reporting +
// sanity-check tests.
func (c *OfflinePasswordList) Size() int {
	if c == nil {
		return 0
	}
	return len(c.set)
}

// normalisePassword lowercases and trims outer whitespace. Internal
// whitespace is preserved (passphrases differ from their collapsed forms).
func normalisePassword(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// defaultBreachedSet is the seed shipped with OfflinePasswordList.
// Append-only; never remove an entry without operator review.
func defaultBreachedSet() map[string]struct{} {
	list := []string{
		// OWASP top-N + universal classics
		"password",
		"password1",
		"password123",
		"123456",
		"12345678",
		"123456789",
		"1234567890",
		"qwerty",
		"qwerty123",
		"qwertyuiop",
		"abc123",
		"111111",
		"000000",
		"letmein",
		"welcome",
		"monkey",
		"dragon",
		"master",
		"baseball",
		"football",
		"iloveyou",
		"sunshine",
		"princess",
		"shadow",
		"superman",
		"trustno1",

		// Operations / sysadmin classics
		"admin",
		"administrator",
		"root",
		"toor",
		"guest",
		"changeme",
		"change_me",
		"changeit",
		"default",
		"test123",
		"test1234",
		"demo",
		"demo123",

		// LeadKart-specific (catches placeholder values from dev seeds)
		"leadkart",
		"leadkart123",
		"leadkart_app",
		"leadkart_app_password",
		"leadkart_test_password",
		"leadkart_test",
		"leadkart_dev",

		// Indian-context common weak passwords
		"india123",
		"bharat123",
		"pharma123",
		"ramesh",
		"krishna",
		"krishna123",
	}
	set := make(map[string]struct{}, len(list))
	for _, p := range list {
		set[normalisePassword(p)] = struct{}{}
	}
	return set
}

// commonBaseWords are the words a composition-passing common password is built on: the
// password is refused when it is one of them behind a trailing run of digits and
// symbols, or in leetspeak (see [OfflinePasswordList]). Sources: the top of the public
// breach corpora (the words behind "Password@123", "Welcome@123", "Admin@123"), and
// the context-specific words NIST SP 800-63B §5.1.1.2 names (this service, its trade,
// its seed placeholders) plus the Indian names, places and devotional words common in
// Indian password dumps. Append-only; never remove an entry without operator review.
func commonBaseWords() []string {
	return []string{
		// Breach-corpus classics
		"password", "pass", "passwd", "passcode", "welcome", "admin", "administrator", "user",
		"login", "letmein", "qwerty", "asdf", "zxcv", "abc", "abcd", "iloveyou", "iloveu",
		"love", "lovely", "monkey", "dragon", "master", "sunshine", "princess", "shadow",
		"superman", "batman", "football", "baseball", "cricket", "soccer", "hello", "secret",
		"freedom", "whatever", "trustno", "test", "testing", "demo", "guest", "default",
		"changeme", "temp", "temporary", "summer", "winter", "spring", "autumn", "monsoon",
		"january", "february", "march", "april", "june", "july", "august", "september",
		"october", "november", "december", "monday", "friday", "sunday", "baby", "family",
		"mother", "father",
		// This service and its trade (context-specific words)
		"leadkart", "lead", "leads", "pharma", "pharmacy", "pharmaceutical", "medical",
		"medicine", "medicines", "chemist", "druggist", "doctor", "health", "healthcare",
		"hospital", "clinic", "tablet", "sales", "office", "company", "manager", "team",
		"distributor", "franchise", "stockist",
		// India: country, places, devotional words, common names
		"india", "bharat", "hindustan", "jaihind", "mumbai", "delhi", "newdelhi", "pune",
		"chennai", "kolkata", "bangalore", "bengaluru", "hyderabad", "ahmedabad", "jaipur",
		"lucknow", "indore", "surat", "nagpur", "patna", "krishna", "radhekrishna", "radhe",
		"ganesh", "ganesha", "ganpati", "shiva", "shivam", "mahadev", "hanuman", "sairam",
		"omsairam", "saibaba", "jaishreeram", "shreeram", "jaimatadi", "durga", "lakshmi",
		"laxmi", "ram", "sita", "om", "rahul", "amit", "sachin", "priya", "pooja", "neha",
		"rohit", "ankit", "sunil", "raju", "ramesh", "suresh", "mahesh", "rajesh", "deepak",
		"manoj", "vijay", "ajay", "sanjay", "anil", "kumar", "sharma", "singh",
	}
}
