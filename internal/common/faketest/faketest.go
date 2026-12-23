// Package faketest draws the values tests used to type out by hand: person names,
// addresses, company names, reasons. Two rules shape it.
//
//   - Human-facing values come from gofakeit, so a test asserts on the behaviour
//     under test and never on a literal its author invented. A hand-written
//     "Correct-Horse-Battery-9!" proves only that the fixture and the assertion
//     share an author.
//   - Every value a UNIQUE constraint sees carries [Faker.Token], taken from a
//     UUIDv7. The test databases outlive one run (pgtest copies a template
//     database rather than rebuilding it), so a fixed literal collides on the
//     second run.
//
// Values are not reproducible run to run: a test that needs a pinned value (money
// math, a clock, a deliberately duplicate mobile) passes that literal itself.
package faketest

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/brianvoe/gofakeit/v7"

	"github.com/leadkart/leadkart-go/internal/common/ids"
)

// ErrorDomain is the reserved domain (RFC 2606) every generated address uses, so a
// stray send can never reach a real inbox.
const ErrorDomain = "http.test"

// Faker is one test's generator. It embeds *gofakeit.Faker, so FirstName, LastName,
// Company, Sentence and the rest are available directly. Construct it with [New]:
// the token and the mobile counter are what make its output safe against a
// database that already holds yesterday's rows.
type Faker struct {
	*gofakeit.Faker

	t     testing.TB
	token string
	// mobiles counts the numbers this Faker has drawn: uq_memberships_tenant_mobile
	// refuses two current members of one company sharing a number, and a test may
	// register two members of one company.
	mobiles uint64
	// labels counts the labels this Faker has drawn: one test creates several members
	// under one prefix (a spawn helper in a loop), and the label ends up in a mail
	// address and in a slug, both unique.
	labels uint64
}

// New returns the generator for one test. gofakeit.New(0) seeds from the platform
// CSPRNG, so two runs produce different values.
func New(t testing.TB) *Faker {
	t.Helper()
	id := ids.NewV7().String()
	return &Faker{Faker: gofakeit.New(0), t: t, token: id[len(id)-8:]}
}

// Token is this test's eight-character run-unique suffix.
func (f *Faker) Token() string { return f.token }

// Label returns "label-token-n": readable in a failure message, unique on every run
// and distinct for every call. The label stays a prefix, so a test that searches for
// the label it passed in finds every row it created. Use it for anything a slug
// collation or a unique constraint sees.
func (f *Faker) Label(label string) string {
	f.labels++
	return fmt.Sprintf("%s-%s-%d", label, f.token, f.labels)
}

// Email returns a deliverable-shaped address that is unique per test.
func (f *Faker) Email(label string) string { return f.Label(label) + "@" + ErrorDomain }

// Password returns a value that satisfies the strictest policy a tenant may store:
// four classes, no spaces, sixteen characters — clear of the eight-character floor
// and of the twelve any tenant has raised it to.
func (f *Faker) Password() string {
	return f.Faker.Password(true, true, true, true, false, 16)
}

// Reason returns a free-text reason of the shape a departure or an impersonation
// records carry.
func (f *Faker) Reason() string { return f.Sentence(3) }

// Mobile returns an Indian mobile number (ten digits, first 6-9), distinct for
// every call on one Faker and, through the token, effectively distinct across runs.
func (f *Faker) Mobile() string {
	f.mobiles++
	uuid := ids.NewV7().String()
	tail := uuid[strings.LastIndex(uuid, "-")+1:] // the trailing 12 hex characters
	n, err := strconv.ParseUint(tail, 16, 64)
	if err != nil {
		f.t.Fatalf("faketest: parse uuid tail %q: %v", tail, err)
	}
	return fmt.Sprintf("9%09d", (n+f.mobiles)%1_000_000_000)
}

// MobileE164 is [Faker.Mobile] in the +91 form a lead or a member row stores.
func (f *Faker) MobileE164() string { return "+91" + f.Mobile() }
