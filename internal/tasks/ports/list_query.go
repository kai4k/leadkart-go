package ports

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// valueError is a filter value the list refuses; its text is the problem's detail.
type valueError string

func (e valueError) Error() string { return string(e) }

// parseListFilter reads the task list's filters. A shared-grammar refusal is a *listquery.Error, a bad value a
// valueError; the sets replace the single values the hand-over reads use.
func parseListFilter(params url.Values) (workitem.ListFilter, error) {
	f := workitem.ListFilter{}
	var err error
	if f.States, err = parseSet(params, "state", workitem.ParseState); err != nil {
		return workitem.ListFilter{}, err
	}
	if f.Types, err = parseSet(params, "type", workitem.ParseType); err != nil {
		return workitem.ListFilter{}, err
	}
	if f.Priorities, err = parseSet(params, "priority", workitem.ParsePriority); err != nil {
		return workitem.ListFilter{}, err
	}
	if err := parseAssignees(params, &f); err != nil {
		return workitem.ListFilter{}, err
	}
	switch box := params.Get("box"); box {
	case "":
	case boxToReview:
		f.ToReview = true
	default:
		return workitem.ListFilter{}, valueError("box must be to_review")
	}
	if f.Reviewer, err = uuidParam(params, "reviewer"); err != nil {
		return workitem.ListFilter{}, err
	}
	if f.LeadID, err = uuidParam(params, "lead_id"); err != nil {
		return workitem.ListFilter{}, err
	}
	if s := strings.TrimSpace(params.Get("open")); s != "" {
		open, err := strconv.ParseBool(s)
		if err != nil {
			return workitem.ListFilter{}, valueError("open must be true or false")
		}
		f.OpenOnly = open
	}
	if f.BatchID, err = uuidParam(params, "batch_id"); err != nil {
		return workitem.ListFilter{}, err
	}
	if s := strings.TrimSpace(params.Get("due_before")); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return workitem.ListFilter{}, valueError("due_before must be RFC3339")
		}
		f.DueBefore = t
	}
	if s := strings.TrimSpace(params.Get("due_after")); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return workitem.ListFilter{}, valueError("due_after must be RFC3339")
		}
		f.DueAfter = t
	}
	days, err := workItemsSpec.ParseDateRange(params, "due")
	if err != nil {
		return workitem.ListFilter{}, err
	}
	offset := commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes
	if days.From != nil {
		f.DueFrom = expiry.DayStart(*days.From, offset)
	}
	if days.To != nil {
		f.DueTo = expiry.DayStart(days.To.AddDate(0, 0, 1), offset)
	}
	return f, nil
}

// uuidParam is the canonical form of an optional UUID parameter.
func uuidParam(params url.Values, name string) (string, error) {
	raw := params.Get(name)
	if raw == "" {
		return "", nil
	}
	id, ok := authn.CanonicalID(raw)
	if !ok {
		return "", valueError(name + " must be a UUID")
	}
	return id, nil
}

// parseAssignees reads `assignee`, in any form of a UUID authn.CanonicalID takes: one is the single filter, several the
// set.
func parseAssignees(params url.Values, f *workitem.ListFilter) error {
	// the shared grammar's cap on distinct values
	if _, err := workItemsSpec.Multi(params, "assignee", func(string) bool { return true }); err != nil {
		return err
	}
	var ids []string
	for _, raw := range params["assignee"] {
		if raw == "" {
			continue
		}
		id, ok := authn.CanonicalID(raw)
		if !ok {
			return valueError("assignee must be a UUID")
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	switch len(ids) {
	case 0:
	case 1:
		f.AssignedToMembershipID = ids[0]
	default:
		f.Assignees = ids
	}
	return nil
}

// parseSet reads a repeated enum filter; a value parse refuses is a valueError.
func parseSet[T any](params url.Values, key string, parse func(string) (T, error)) ([]T, error) { // arch-test:bare-any-generic — the three task enums share no constraint.
	values, err := workItemsSpec.Multi(params, key, func(string) bool { return true })
	if err != nil {
		return nil, err
	}
	var out []T
	for _, v := range values {
		parsed, err := parse(v)
		if err != nil {
			return nil, valueError(err.Error())
		}
		out = append(out, parsed)
	}
	return out, nil
}

// addTeam reads `team`, the member and everyone under them, and adds them to the named assignees as one set; a team
// that leaves nobody reads nothing. Neither is checked against the caller's scope: the list cuts the result with it
// (ADR 0076 section 2.3, what the caller assigned included), so the filters only narrow.
func addTeam(ctx context.Context, team command.TeamReader, tenantID tenancy.ID, params url.Values, f *workitem.ListFilter) error {
	heads, err := workItemsSpec.Members(params, "team")
	if err != nil {
		return err
	}
	if len(heads) == 0 {
		return nil
	}
	if len(heads) > 1 {
		return valueError("team: one member id")
	}
	nodes, err := team.Subtree(ctx, tenantID, heads[0])
	if err != nil {
		return &teamReadError{err}
	}
	set := append([]string{}, f.Assignees...)
	if f.AssignedToMembershipID != "" {
		set = append(set, f.AssignedToMembershipID)
	}
	f.AssignedToMembershipID, f.Assignees = "", set
	for _, n := range nodes {
		if id, ok := authn.CanonicalID(n.ID); ok && !slices.Contains(f.Assignees, id) {
			f.Assignees = append(f.Assignees, id)
		}
	}
	return nil
}

// teamReadError is a reporting tree that could not be read (500).
type teamReadError struct{ err error }

func (e *teamReadError) Error() string { return "tasks: read team: " + e.err.Error() }

func (e *teamReadError) Unwrap() error { return e.err }
