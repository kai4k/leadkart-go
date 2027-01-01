package ports

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// server carries what every Purchase handler needs: the logger, the application facade and the writer of
// downloaded files.
type server struct {
	log      *slog.Logger
	a        app.Application
	exporter *tablehttp.Exporter
	requests tablehttp.Requester
}

// AddRoutes registers the Purchase HTTP handlers on mux per Mat Ryer 2024 canon, all under /api/v1/purchase/.
//
// Per-handler permission gates (the closed catalogue, ADR 0036):
//
//	suppliers   purchase.suppliers.read / .manage
//	orders      purchase.orders.read / .manage
//	receipts    purchase.orders.read (GET) / purchase.receipts.manage (POST; purchase.receipts.direct to post without an order)
//	bills       purchase.bills.read / .manage (debit notes take .manage too)
//	payments    purchase.payments.read / .record (payables and opening payables take .read); credit applications, their
//	            reversals and payment cancellations take .record
//	opening payables: the fill of a bill's missing number takes purchase.suppliers.import
//	materials   purchase.materials.read / .manage
//	job work    purchase.jobwork.read / .manage; the ITC-04 file takes .read and .export
//	summary     any purchase read permission
//	import      purchase.suppliers.import (POST /suppliers/bulk)
//
// There is no purchase-order approval (owner decision 2026-11-30): placing an order needs only .manage.
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier,
	stampValidator authn.StampValidator, exporter *tablehttp.Exporter,
	requests tablehttp.Requester,
) {
	if verifier == nil || stampValidator == nil {
		return
	}
	if a.Now == nil {
		panic("purchase: Application.Now is required")
	}
	if exporter == nil {
		panic("purchase: an exporter is required")
	}
	if requests == nil {
		panic("purchase: an export requester is required")
	}
	s := server{log: log, a: a, exporter: exporter, requests: requests}
	pu := permission.IdentityPermissions.Purchase

	s.supplierRoutes(mux, verifier, stampValidator)
	s.materialRoutes(mux, verifier, stampValidator)
	s.orderRoutes(mux, verifier, stampValidator)
	s.receiptRoutes(mux, verifier, stampValidator)
	s.billRoutes(mux, verifier, stampValidator)
	s.paymentRoutes(mux, verifier, stampValidator)
	addExportRoutes(mux, s, verifier, stampValidator, exporter, requests)
	s.creditApplicationRoutes(mux, verifier, stampValidator)
	s.importCreditRoutes(mux, verifier, stampValidator)
	s.openingPayableRoutes(mux, verifier, stampValidator)
	s.debitNoteRoutes(mux, verifier, stampValidator)
	s.jobWorkRoutes(mux, verifier, stampValidator)
	s.reportRoutes(mux, verifier, stampValidator)
	summary := authn.RequireAnyPermission(verifier, stampValidator,
		pu.Suppliers.Read, pu.Orders.Read, pu.Bills.Read, pu.Payments.Read, pu.Materials.Read, pu.JobWork.Read)
	mux.Handle("GET /api/v1/purchase/summary", summary(http.HandlerFunc(s.getSummary)))
	ordersRead := authn.RequirePermission(verifier, stampValidator, pu.Orders.Read)
	mux.Handle("GET /api/v1/purchase/reorder-suggestions", ordersRead(http.HandlerFunc(s.reorderSuggestions)))
}

// ----- shared handler helpers ------------------------------------------------------------

// actorTenant resolves the caller's membership and company, writing 401 and returning ok=false on failure.
func actorTenant(w http.ResponseWriter, r *http.Request) (memberid.ID, tenancy.ID, bool) {
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", "", false
	}
	eff, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", "", false
	}
	return memberid.ID(c.MembershipID), tenancy.ID(eff), true
}

// pathID reads a canonical UUID path value, answering 400 invalid_id for anything else (the one path-id rule,
// [httpanswer.PathID]).
func pathID(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	return httpanswer.PathID(w, r, name)
}

// optionalID reads an optional canonical UUID query value ("" = none), answering 400 invalid_id for a bad one (the one
// query-id rule, [httpanswer.QueryID]).
func optionalID(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	return httpanswer.QueryID(w, name, r.URL.Query().Get(name))
}

// bodyID reads a UUID a body names, canonical (an upper-case id is the same record), answering 422 validation_failed
// with errors[field] = [invalid_id] for anything else.
func bodyID(w http.ResponseWriter, field, raw string) (string, bool) {
	id, ok := authn.CanonicalID(raw)
	if !ok {
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidationFailed, map[string][]string{field: {errCodeInvalidID}})
		return "", false
	}
	return id, true
}

// optionalBodyID is [bodyID] for an id the body may leave out: an empty one stays empty.
func optionalBodyID(w http.ResponseWriter, field, raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	return bodyID(w, field, raw)
}

// lineField names a field of line i of a body's lines (lines[i].field), as a refusal keys it.
func lineField(i int, field string) string {
	return "lines[" + strconv.Itoa(i) + "]." + field
}

// decode reads a JSON body, answering 400 for malformed input. Unknown fields are refused: a typo in a
// field name must not silently drop a quantity or a rate.
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON for this route")
		return false
	}
	return true
}

// dateField parses a required-or-optional YYYY-MM-DD body field, answering 400 for a malformed one.
func dateField(w http.ResponseWriter, field, raw string) (time.Time, bool) {
	d, parsed := parseDay(raw)
	if !parsed {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidDate, errDate(field))
		return time.Time{}, false
	}
	return d, true
}

// dateRange reads a list's `<name>_from` and `<name>_to` (YYYY-MM-DD, either left out), answering 400
// invalid_<name>_from, invalid_<name>_to or invalid_<name>_range.
func dateRange(w http.ResponseWriter, r *http.Request, name string) (query.DateRange, bool) {
	q := r.URL.Query()
	from, ok := parseDay(q.Get(name + "_from"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, listquery.FromCode(name), name+"_from must be YYYY-MM-DD")
		return query.DateRange{}, false
	}
	to, ok := parseDay(q.Get(name + "_to"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, listquery.ToCode(name), name+"_to must be YYYY-MM-DD")
		return query.DateRange{}, false
	}
	if !from.IsZero() && !to.IsZero() && to.Before(from) {
		httpanswer.WriteProblem(w, http.StatusBadRequest, listquery.RangeCode(name), name+"_to is before "+name+"_from")
		return query.DateRange{}, false
	}
	return query.DateRange{From: from, To: to}, true
}

// pageQuery reads the keyset position of a list from the query string, answering 400 for a bad cursor or page size;
// bound is the list and its filters (query cursor_filters.go), so a cursor of another filter is a bad one.
func pageQuery(w http.ResponseWriter, r *http.Request, bound pagination.Binding) (query.Page, bool) {
	q := r.URL.Query()
	cursor, err := pagination.Decode(q.Get("cursor"), bound)
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, "invalid cursor")
		return query.Page{}, false
	}
	size, ok := httpanswer.PageSize(w, q.Get("page_size"))
	if !ok {
		return query.Page{}, false
	}
	return query.Page{Cursor: cursor, PageSize: pagination.ClampPageSize(size)}, true
}

// maxSearchRunes bounds the search text of a list.
const maxSearchRunes = 100

// searchPageQuery is [pageQuery] for a list with a search box: `q`, trimmed, is a document number or the
// start of a supplier's name (2..100 characters; 400 search_query_too_short / search_query_too_long).
func searchPageQuery(w http.ResponseWriter, r *http.Request, bound func(q string) pagination.Binding) (query.Page, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("q"))
	p, ok := pageQuery(w, r, bound(raw))
	if !ok {
		return p, false
	}
	p.Q, ok = searchText(w, raw)
	return p, ok
}

// searchText checks a search box's text, already trimmed: empty is no search.
func searchText(w http.ResponseWriter, raw string) (string, bool) {
	switch n := utf8.RuneCountInString(raw); {
	case n == 0:
		return "", true
	case n < 2:
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeSearchQueryTooShort, "q must be at least 2 characters")
		return "", false
	case n > maxSearchRunes:
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeSearchQueryTooLong, "q must be at most 100 characters")
		return "", false
	}
	return raw, true
}

// created answers a create: 201 with the new id, its number and any warnings (ADR 0074's own envelope for a create).
func created(w http.ResponseWriter, id, number string, warnings []string) {
	createdWith(w, id, number, "", warnings)
}

// createdWith answers a create of a saga document with its status (pending until Inventory answers).
func createdWith(w http.ResponseWriter, id, number, status string, warnings []string) {
	httpanswer.WriteJSON(w, http.StatusCreated, CreatedResponse{ID: id, Number: number, Warnings: warnings, Status: status})
}

// answerWrite answers a write on an existing resource (ADR 0074): the resource as its GET returns it to a
// caller who holds the GET's permission, else 204; a read that fails after the commit is logged and answers 204.
func answerWrite[T any](w http.ResponseWriter, r *http.Request, s server, readPerm, op string, err error, read func(ctx context.Context) (T, error)) { // arch-test:bare-any-generic — carries the response DTO; T is only marshalled.
	httpanswer.Answer(w, r, httpanswer.Mutation[T]{
		Log: s.log, What: "purchase: read after " + op, Status: http.StatusOK, Err: err,
		MapErr:    func(w http.ResponseWriter, err error) { writeRefusal(w, s.log, r, err, op) },
		MayRead:   func(ctx context.Context) bool { return authn.Satisfies(ctx, readPerm) },
		Read:      read,
		Hidden:    isNotFound,
		WriteJSON: httpanswer.WriteJSON,
	})
}

// writeOK answers 200 with a JSON body.
func writeOK(w http.ResponseWriter, body any) { httpanswer.WriteJSON(w, http.StatusOK, body) }

// fail logs and answers a failed read or command.
func (s server) fail(w http.ResponseWriter, r *http.Request, err error, op string) {
	writeRefusal(w, s.log, r, err, op)
}

// hasPermission reports whether the caller holds the permission.
func hasPermission(r *http.Request, name string) bool { return authn.Satisfies(r.Context(), name) }
