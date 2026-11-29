package bulktransfer

import (
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// ReasonMaxBytes is the longest reason a bulk transfer carries: the limit of the assignment
// history's reason (crm.assignment_history), applied the same to every module's bulk call.
const ReasonMaxBytes = 1000

// Wire codes shared by every bulk transfer.
const (
	CodeInvalidMembershipID = "invalid_membership_id"
	CodeInvalidSelection    = "invalid_selection"
	CodeReasonRequired      = "reason_required"
	CodeSameAssignee        = "same_assignee"
)

// Problem is a refused request: the HTTP status (400 malformed, 422 a rule), the stable wire code
// and what to tell the caller. A transport answers it with its own error writer.
type Problem struct {
	Status  int
	Code    string
	Message string
}

// Codes are the per-module wire codes of the record ids: each module names its own records.
type Codes struct {
	InvalidID string // a record id is not a UUID
	TooMany   string // more than [Max] record ids
}

// Request is a bulk transfer. [Parse] takes it as the module's DTO carries it and returns it
// parsed: canonical ids, the reason trimmed.
type Request struct {
	To     string
	Reason string
	IDs    []string
	From   string
	// Batch names a third way to select: everything one earlier call (a leaver's handover) moved,
	// by the batch id its history rows share. Exclusive with IDs and From; "" for a module that
	// has no such selection.
	Batch string
}

// Parse turns the body into a parsed [Request], or the 400 that names what is malformed: the target, a
// record id, a source member, too many ids, or a selection that is not exactly one of ids / source
// member. canon canonicalises a UUID (false = not one). It checks the shape only; the rules a
// well-formed request must also meet (reason, target) are [Request.Validate], which a handler
// runs after the scope check (ADR 0076 W2: 400, then 403, then 422).
func Parse(raw Request, canon func(string) (string, bool), codes Codes) (Request, *Problem) {
	to, ok := canon(raw.To)
	if !ok {
		return Request{}, &Problem{http.StatusBadRequest, CodeInvalidMembershipID, "to_assignee_membership_id must be a UUID"}
	}
	req := Request{To: to, Reason: strings.TrimSpace(raw.Reason)}
	for _, s := range raw.IDs {
		id, ok := canon(s)
		if !ok {
			return Request{}, &Problem{http.StatusBadRequest, codes.InvalidID, "record ids must be UUIDs"}
		}
		req.IDs = append(req.IDs, id)
	}
	if len(req.IDs) > Max {
		return Request{}, &Problem{http.StatusBadRequest, codes.TooMany, "at most 500 record ids per call"}
	}
	if raw.From != "" {
		from, ok := canon(raw.From)
		if !ok {
			return Request{}, &Problem{http.StatusBadRequest, CodeInvalidMembershipID, "from_assignee_membership_id must be a UUID"}
		}
		req.From = from
	}
	if raw.Batch != "" {
		batch, ok := canon(raw.Batch)
		if !ok {
			return Request{}, &Problem{http.StatusBadRequest, CodeInvalidSelection, "from_batch_id must be a UUID"}
		}
		if len(req.IDs) > 0 || req.From != "" {
			return Request{}, &Problem{http.StatusBadRequest, CodeInvalidSelection, "name one of record ids, from_assignee_membership_id or from_batch_id"}
		}
		req.Batch = batch
		return req, nil
	}
	if CheckSelection(len(req.IDs), req.From) != nil {
		return Request{}, &Problem{http.StatusBadRequest, CodeInvalidSelection, "name either record ids or from_assignee_membership_id, not both"}
	}
	return req, nil
}

// Validate is the 422 half: a reason that is present, free of U+0000 and within [ReasonMaxBytes]
// (the same code a single assignment answers), and a source member that is not the target.
func (r Request) Validate() *Problem {
	if r.Reason == "" { // Parse has trimmed it
		return &Problem{http.StatusUnprocessableEntity, CodeReasonRequired, "reason is required for a bulk transfer"}
	}
	if err := textlimit.Bytes("reason", r.Reason, ReasonMaxBytes); err != nil {
		te, _ := textlimit.Of(err)
		return &Problem{http.StatusUnprocessableEntity, te.Code(), te.Error()}
	}
	if r.From != "" && r.From == r.To {
		return &Problem{http.StatusUnprocessableEntity, CodeSameAssignee, "the new assignee is the member the records are taken from"}
	}
	return nil
}

// Skip is a record the call did not move and why.
type Skip[ID comparable] struct {
	ID   ID
	Code string
}

// Result is the answer of one call, the same shape for every module: the batch id the moves
// share, how many records now sit with the target (a record the target already held counts, so a
// repeated call reports the same number), the skips, and how many more of the source member's
// records match (call again while it is above zero).
//
// Transaction semantics differ on purpose and are part of the contract (ADR 0074 section 4): CRM
// moves every lead in ONE transaction (the assignment, its history row and the reminders commit
// together, all-or-nothing); Tasks commits each task in its own (a call that stops part-way has
// moved some and is safe to repeat). Both are idempotent under the same X-Command-Id.
type Result[ID comparable] struct {
	BatchID   string
	Assigned  int
	Skipped   []Skip[ID]
	Remaining int
}
