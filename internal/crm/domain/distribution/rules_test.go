package distribution_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var now = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

func member() string { return ids.NewV7().String() }

func rulesOf(t *testing.T, in distribution.Input) *distribution.Rules {
	t.Helper()
	r, err := distribution.NewRules(tenant.ID(ids.NewV7().String()), in, member(), now)
	require.NoError(t, err)
	return r
}

func noOpen(string) int { return 0 }

// The first rule that matches the lead decides, in the order given: a territory rule above a round robin wins for its own pincodes, and
// the round robin takes the rest.
func TestPick_TerritoryBeforeRoundRobin(t *testing.T) {
	t.Parallel()
	pune, any1, any2 := member(), member(), member()
	r := rulesOf(t, distribution.Input{Rules: []distribution.RuleInput{
		{Kind: distribution.KindTerritory, Match: distribution.Match{PincodePrefixes: []string{"411"}}, Members: []string{pune}},
		{Kind: distribution.KindRoundRobin, Members: []string{any1, any2}},
	}})
	got, ok := r.Pick(distribution.LeadFacts{Pincode: "411001"}, noOpen)
	require.True(t, ok)
	require.Equal(t, distribution.Pick{Member: pune, RuleIndex: 0}, got)

	first, _ := r.Pick(distribution.LeadFacts{Pincode: "110001"}, noOpen)
	second, _ := r.Pick(distribution.LeadFacts{Pincode: "110002"}, noOpen)
	third, _ := r.Pick(distribution.LeadFacts{Pincode: "110003"}, noOpen)
	require.Equal(t, []string{any1, any2, any1}, []string{first.Member, second.Member, third.Member}, "the round robin hands out in turn")
	require.Equal(t, 1, first.RuleIndex)
}

// A territory names pincode prefixes, districts and states; a lead must match every group the rule names, and a group matches on any
// one of its entries (district without regard to case).
func TestPick_MatchesEveryGroupTheRuleNames(t *testing.T) {
	t.Parallel()
	m := member()
	r := rulesOf(t, distribution.Input{Rules: []distribution.RuleInput{
		{Kind: distribution.KindTerritory, Match: distribution.Match{Districts: []string{"Pune", "Satara"}, States: []string{"27"}}, Members: []string{m}},
	}})
	for name, f := range map[string]distribution.LeadFacts{
		"district and state": {District: "pune", StateCode: "27"},
		"another district":   {District: "Nashik", StateCode: "27"},
		"another state":      {District: "Pune", StateCode: "07"},
		"no facts":           {},
	} {
		_, ok := r.Pick(f, noOpen)
		require.Equal(t, name == "district and state", ok, name)
	}
}

// A member at the cap of open leads is passed over; when every member of the rule is, the next rule is tried.
func TestPick_SkipsMembersAtCap(t *testing.T) {
	t.Parallel()
	a, b, c := member(), member(), member()
	two := 2
	r := rulesOf(t, distribution.Input{CapOpenLeads: &two, Rules: []distribution.RuleInput{
		{Kind: distribution.KindRoundRobin, Members: []string{a, b}},
		{Kind: distribution.KindRoundRobin, Members: []string{c}},
	}})
	open := map[string]int{a: 2, b: 1}
	got, ok := r.Pick(distribution.LeadFacts{}, func(m string) int { return open[m] })
	require.True(t, ok)
	require.Equal(t, b, got.Member, "a is at the cap, b is not")
	open[b] = 2
	got, ok = r.Pick(distribution.LeadFacts{}, func(m string) int { return open[m] })
	require.True(t, ok)
	require.Equal(t, distribution.Pick{Member: c, RuleIndex: 1}, got, "both are at the cap: the next rule")
}

// No rule decides: the fallback member, and with none (or the fallback at the cap) nobody: the lead stays in the pool.
func TestPick_FallbackThenPool(t *testing.T) {
	t.Parallel()
	pune, fallback := member(), member()
	rules := []distribution.RuleInput{{Kind: distribution.KindTerritory, Match: distribution.Match{PincodePrefixes: []string{"411"}}, Members: []string{pune}}}
	elsewhere := distribution.LeadFacts{Pincode: "110001"}

	got, ok := rulesOf(t, distribution.Input{Rules: rules, FallbackMembershipID: fallback}).Pick(elsewhere, noOpen)
	require.True(t, ok)
	require.Equal(t, distribution.Pick{Member: fallback, RuleIndex: distribution.FallbackIndex}, got)

	_, ok = rulesOf(t, distribution.Input{Rules: rules}).Pick(elsewhere, noOpen)
	require.False(t, ok, "no fallback: the pool")

	one := 1
	_, ok = rulesOf(t, distribution.Input{Rules: rules, FallbackMembershipID: fallback, CapOpenLeads: &one}).Pick(elsewhere, func(string) int { return 1 })
	require.False(t, ok, "a fallback at the cap: the pool")
}

// What a rule set may hold.
func TestRules_RefuseWhatCannotRoute(t *testing.T) {
	t.Parallel()
	m := member()
	zero, big := 0, 721
	twenty1 := make([]distribution.RuleInput, 21)
	for i := range twenty1 {
		twenty1[i] = distribution.RuleInput{Kind: distribution.KindRoundRobin, Members: []string{m}}
	}
	fifty1 := make([]string, 51)
	for i := range fifty1 {
		fifty1[i] = member()
	}
	for name, c := range map[string]struct {
		in    distribution.Input
		field string
		code  string
	}{
		"21 rules":                 {distribution.Input{Rules: twenty1}, "rules", "too_many"},
		"51 members":               {distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: fifty1}}}, "rules[0].members", "too_many"},
		"no members":               {distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin}}}, "rules[0].members", "required"},
		"a member twice":           {distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{m, m}}}}, "rules[0].members", "duplicate"},
		"a member that is no id":   {distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{"x"}}}}, "rules[0].members", "invalid_id"},
		"an unknown kind":          {distribution.Input{Rules: []distribution.RuleInput{{Kind: "random", Members: []string{m}}}}, "rules[0].kind", "invalid_kind"},
		"a territory with no area": {distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindTerritory, Members: []string{m}}}}, "rules[0]", "territory_needs_an_area"},
		"a state that is no code":  {distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindTerritory, Match: distribution.Match{States: []string{"Goa"}}, Members: []string{m}}}}, "rules[0].states", "invalid_state"},
		"a pincode prefix":         {distribution.Input{Rules: []distribution.RuleInput{{Kind: distribution.KindTerritory, Match: distribution.Match{PincodePrefixes: []string{"41x"}}, Members: []string{m}}}}, "rules[0].pincode_prefixes", "invalid_pincode_prefix"},
		"a cap of none":            {distribution.Input{CapOpenLeads: &zero}, "cap_open_leads", "too_small"},
		"a first call of 721 h":    {distribution.Input{FirstCallHours: &big}, "first_call_hours", "out_of_range"},
		"a fallback that is no id": {distribution.Input{FallbackMembershipID: "x"}, "fallback_membership_id", "invalid_id"},
	} {
		_, err := distribution.NewRules(tenant.ID(ids.NewV7().String()), c.in, member(), now)
		require.ErrorIs(t, err, distribution.ErrInvalid, name)
		fe, ok := fieldcheck.Of(err)
		require.True(t, ok, name)
		require.Equal(t, c.field, fe.Field, name)
		require.Equal(t, c.code, fe.Code, name)
	}
}

// Member ids are kept in the one form Postgres answers, so the open-lead counts (keyed by it) find them: an upper-case id is stored lower
// case, and the same member in two spellings is a duplicate.
func TestRules_MemberIdsAreCanonical(t *testing.T) {
	t.Parallel()
	m, f := member(), member()
	r, err := distribution.NewRules(tenant.ID(ids.NewV7().String()), distribution.Input{
		Rules:                []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{strings.ToUpper(m)}}},
		FallbackMembershipID: strings.ToUpper(f),
	}, member(), now)
	require.NoError(t, err)
	require.Equal(t, []string{m}, r.Items()[0].Members)
	require.Equal(t, f, r.FallbackMembershipID())

	_, err = distribution.NewRules(tenant.ID(ids.NewV7().String()), distribution.Input{
		Rules: []distribution.RuleInput{{Kind: distribution.KindRoundRobin, Members: []string{m, strings.ToUpper(m)}}},
	}, member(), now)
	fe, ok := fieldcheck.Of(err)
	require.True(t, ok)
	require.Equal(t, "duplicate", fe.Code)
}
