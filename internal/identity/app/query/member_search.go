package query

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Member search bounds (GET /api/v1/users/search). Measured in characters
// after trimming.
const (
	memberSearchMinLen       = 2
	memberSearchMaxLen       = 100
	memberSearchDefaultLimit = 10
	memberSearchMaxLimit     = 20
)

// ErrMemberSearchQueryTooShort is returned for a query of fewer than 2 characters after trimming.
var ErrMemberSearchQueryTooShort = errors.New("member search: query too short (min 2 characters)")

// ErrMemberSearchQueryTooLong is returned for a query of more than 100 characters after trimming.
var ErrMemberSearchQueryTooLong = errors.New("member search: query too long (max 100 characters)")

// MemberHit is one picker row. It carries what a picker needs to show a person
// and nothing else: no email, no phone, no person id. Status is active or inactive (a switched-off
// member is still with the company); a member who left is never a hit.
type MemberHit struct {
	MembershipID string
	DisplayName  string
	Designation  string
	Status       string
}

// Within bounds a member search to the members the caller may assign to (ADR 0076 W5). The zero
// value searches NOBODY, so a search that was never given its reach cannot list the company.
type Within struct {
	unrestricted bool
	ids          []string
}

// Anyone is the whole company: no bound.
func Anyone() Within { return Within{unrestricted: true} }

// Only bounds the search to these membership ids (the index still offers only members who have not left).
func Only(ids []string) Within { return Within{ids: ids} }

// Unrestricted reports whether the search is bounded at all.
func (w Within) Unrestricted() bool { return w.unrestricted }

// IDs are the members the search is bounded to; meaningless when unrestricted.
func (w Within) IDs() []string { return w.ids }

// MemberSearcher is the consumer-side port of the member search: the members
// of one tenant who are still with the company (active or inactive, never left) whose display name contains q (a case-insensitive
// substring; the adapter owns pattern escaping), best first, at most limit,
// among the members `within` allows.
type MemberSearcher interface {
	SearchCurrentMembers(ctx context.Context, tenantID tenancy.ID, q string, limit int, within Within) ([]MemberHit, error)
}

// SearchMembersQuery carries the validated-at-the-handler request inputs.
type SearchMembersQuery struct {
	TenantID tenancy.ID
	Q        string
	Limit    int
	// Reach is what the caller's permissions give (the CRM lead scope, the one rule of who may be
	// assigned a lead): the whole company, their team, or themself. The zero value reaches nobody.
	Reach leadscope.Input
	// ForTask picks whom to give a task to ([leadscope.TaskTargets]); Reach then comes from
	// authn.TaskTargetInput.
	ForTask bool
}

// SearchMembersHandler runs the picker search.
type SearchMembersHandler struct {
	index MemberSearcher
	team  ReportingTree
}

// NewSearchMembersHandler wires the handler. team is the reporting-tree reader behind the team
// tier of the reach (bound in the composition root); nil is fine only where no caller has a team tier.
func NewSearchMembersHandler(index MemberSearcher, team ReportingTree) SearchMembersHandler {
	if index == nil {
		panic("query: NewSearchMembersHandler member search index required")
	}
	return SearchMembersHandler{index: index, team: team}
}

// Handle trims q, enforces 2-100 characters, clamps limit to 1-20 (default 10)
// and returns the matches. The tenant is explicit (ADR 0062); the adapter
// binds it for RLS and in the SQL.
func (h SearchMembersHandler) Handle(ctx context.Context, q SearchMembersQuery) ([]MemberHit, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("search_members: tenant id required")
	}
	text := strings.TrimSpace(q.Q)
	switch n := utf8.RuneCountInString(text); {
	case n < memberSearchMinLen:
		return nil, ErrMemberSearchQueryTooShort
	case n > memberSearchMaxLen:
		return nil, ErrMemberSearchQueryTooLong
	}
	limit := q.Limit
	if limit <= 0 {
		limit = memberSearchDefaultLimit
	}
	limit = min(limit, memberSearchMaxLimit)
	scope, err := h.reach(ctx, q)
	if err != nil {
		return nil, err
	}
	within := Only(scope.Members())
	if scope.Unrestricted() {
		within = Anyone()
	}
	hits, err := h.index.SearchCurrentMembers(ctx, q.TenantID, text, limit, within)
	if err != nil {
		return nil, fmt.Errorf("search_members: %w", err)
	}
	if hits == nil {
		hits = []MemberHit{}
	}
	return hits, nil
}

// reach is whom the search may offer: the task target rule, or the lead scope.
func (h SearchMembersHandler) reach(ctx context.Context, q SearchMembersQuery) (leadscope.Scope, error) {
	if q.ForTask {
		scope, err := leadscope.TaskTargets(ctx, h.team, q.TenantID, q.Reach.MembershipID, q.Reach.All)
		if err != nil {
			return leadscope.Scope{}, fmt.Errorf("search_members: %w", err)
		}
		return scope, nil
	}
	var subtree []hierarchy.Node
	if root := q.Reach.TeamRoot(); root != "" {
		nodes, err := h.team.Subtree(ctx, q.TenantID, root)
		if err != nil {
			return leadscope.Scope{}, fmt.Errorf("search_members: list team: %w", err)
		}
		subtree = nodes
	}
	return leadscope.Resolve(q.Reach, subtree), nil
}
