package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

const (
	minDocketQueryChars   = 3
	maxDocketQueryChars   = 100
	minCustomerQueryChars = 3
	maxCustomerQueryChars = 100
	maxCarrierChars       = 200
)

// notesListKeys are every parameter of the note list: GET ?order_id= answers one note and refuses them.
var notesListKeys = append([]string{"sort", "cursor", "page_size"}, consignmentNotesSpec.Filters...)

// notesScope is the caller's ORDERS lead scope, the rule a consignment note follows (ADR 0076 N-9).
func notesScope(ctx context.Context, a app.Application) (leadscope.Scope, error) {
	p := permission.IdentityPermissions.Orders.Orders
	return authn.ResolveLeadScope(ctx, a.LeadTeam, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
}

// noteListParams is the parsed note list: the query (without the caller's scope) and the sort the answer names.
type noteListParams struct {
	query query.ListConsignmentNotesPageQuery
	sort  string
}

// parseNoteList reads the note list's query through its registered spec; a refusal is answered (400) and false.
func parseNoteList(w http.ResponseWriter, log *slog.Logger, r *http.Request, tid tenancy.ID) (noteListParams, bool) {
	q := r.URL.Query()
	none := noteListParams{}
	fail := func(err error) (noteListParams, bool) {
		if !httpanswer.ListQueryProblem(w, err) {
			log.ErrorContext(r.Context(), "dispatch: list consignment notes: query", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		}
		return none, false
	}
	refuse := func(code, msg string) (noteListParams, bool) {
		httpanswer.WriteProblem(w, http.StatusBadRequest, code, msg)
		return none, false
	}
	opt, err := consignmentNotesSpec.ParseSortQuery(q)
	if err != nil {
		return fail(err)
	}
	out := query.ListConsignmentNotesPageQuery{TenantID: tid, Sort: opt.Sort}
	if out.Cursor, err = pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListDispatchConsignmentNotes, tid.String()), opt.Sort.String(), opt.Kind); err != nil {
		return fail(err)
	}
	var ok bool
	if out.PageSize, ok = httpanswer.PageSize(w, q.Get("page_size")); !ok {
		return none, false
	}
	// A bad status keeps its own code, so it is checked before the spec's reader answers the generic one.
	for _, s := range q["status"] {
		if s = strings.TrimSpace(s); s != "" && !validStatus(s) {
			return refuse(errCodeInvalidStatusFilter, "status must be one of pending, dispatching, dispatch_failed, dispatched, in_transit, delivered, failed, withdrawn")
		}
	}
	if out.Statuses, err = consignmentNotesSpec.Multi(q, "status", validStatus); err != nil {
		return fail(err)
	}
	if out.Carriers, err = consignmentNotesSpec.Multi(q, "carrier", func(v string) bool { return utf8.RuneCountInString(v) <= maxCarrierChars }); err != nil {
		return fail(err)
	}
	if out.FailureReasons, err = consignmentNotesSpec.Multi(q, "failure_reason", func(v string) bool { return utf8.RuneCountInString(v) <= maxCarrierChars }); err != nil {
		return fail(err)
	}
	switch out.Eway = q.Get("eway"); out.Eway {
	case "", "missing", "recorded":
	default:
		return refuse(errCodeInvalidFilter, "eway must be missing or recorded")
	}
	if out.Created, err = consignmentNotesSpec.ParseDateRange(q, "created"); err != nil {
		return fail(err)
	}
	if out.Dispatched, err = consignmentNotesSpec.ParseDateRange(q, "dispatched"); err != nil {
		return fail(err)
	}
	if out.Owners, err = consignmentNotesSpec.Owners(q); err != nil {
		return fail(err)
	}
	if out.Owners.Unassigned {
		return refuse(errCodeInvalidFilter, "owner: the note list has no unassigned orders to ask for")
	}
	if out.Docket, err = consignmentNotesSpec.PrefixQuery(q, "docket", minDocketQueryChars, maxDocketQueryChars); err != nil {
		return fail(err)
	}
	out.Customer = strings.TrimSpace(q.Get("customer"))
	if code, msg := refusedCustomerQuery(out.Customer); code != "" {
		return refuse(code, msg)
	}
	return noteListParams{query: out, sort: opt.Sort.String()}, true
}

// refusedCustomerQuery answers the code and message of a customer search out of bounds, or two empty strings.
func refusedCustomerQuery(customer string) (code, msg string) {
	switch n := utf8.RuneCountInString(customer); {
	case n == 0:
	case n < minCustomerQueryChars:
		return errCodeCustomerQueryTooShort, "customer must be at least 3 characters"
	case n > maxCustomerQueryChars:
		return errCodeCustomerQueryTooLong, "customer must be at most 100 characters"
	}
	return "", ""
}

func validStatus(s string) bool {
	_, err := consignmentnote.ParseStatus(s)
	return err == nil
}

// listNotes is GET /api/v1/dispatch/consignment-notes without order_id (C-3): the keyset list of notes,
// newest first, filtered, inside the caller's orders scope.
func listNotes(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID) {
	p, ok := parseNoteList(w, log, r, tid)
	if !ok {
		return
	}
	scope, err := notesScope(r.Context(), a)
	if err != nil {
		log.ErrorContext(r.Context(), "dispatch: list consignment notes: scope", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		return
	}
	p.query.Scope = scope
	page, err := a.Queries.ListConsignmentNotes.Handle(r.Context(), p.query)
	switch {
	case errors.Is(err, query.ErrDocketSearchTooBroad):
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeSearchTooBroad, "too many docket numbers match; type more of the number")
		return
	case errors.Is(err, query.ErrCustomerSearchTooBroad):
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeCustomerQueryTooBroad, "too many customers match; type more of the name")
		return
	case err != nil:
		if !httpanswer.ListQueryProblem(w, err) {
			log.ErrorContext(r.Context(), "dispatch: list consignment notes", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		}
		return
	}
	out := ListConsignmentNotesResponse{Items: make([]ConsignmentNoteDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: p.sort}
	for _, v := range page.Items {
		out.Items = append(out.Items, consignmentNoteToDto(v))
	}
	httpanswer.WriteJSON(w, http.StatusOK, out)
}
