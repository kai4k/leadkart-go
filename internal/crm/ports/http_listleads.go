package ports

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// listLeadsRequest is a parsed GET /api/v1/crm/leads query.
type listLeadsRequest struct {
	filter crmlead.ListFilter
	days   query.LeadDays
	owners listquery.OwnerQuery
	sort   listquery.Sort
	cursor pagination.Cursor
	left   bool // assignee_status=left: the handover queue
}

func refusal(code, detail string) error { return &listquery.Error{Code: code, Detail: detail} }

// anyOf reads a multi-value filter whose values the parser judges; blank values are off.
func anyOf(q url.Values, key string, valid func(string) bool) ([]string, error) {
	return leadsList.Multi(q, key, valid)
}

func always(string) bool { return true }

// oneValue reads a filter of one list that takes a single value of a closed set.
func oneValue(spec *listquery.ListSpec, q url.Values, key string, valid func(string) bool) (string, error) {
	vs, err := spec.Multi(q, key, valid)
	if err != nil || len(vs) == 0 {
		return "", err
	}
	if len(vs) > 1 {
		return "", refusal(listquery.CodeInvalidFilter, key+": one value")
	}
	return vs[0], nil
}

// enumValues reads a multi-value filter of a closed set the domain parses.
func enumValues[T any](q url.Values, key string, parse func(string) (T, error)) ([]T, error) {
	vs, err := anyOf(q, key, func(s string) bool { _, e := parse(s); return e == nil })
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(vs))
	for _, v := range vs {
		t, _ := parse(v)
		out = append(out, t)
	}
	return out, nil
}

// the multi-value filters that are plain text lists, and the field each lands in
var textFilters = []struct {
	key   string
	valid func(string) bool
	dst   func(*crmlead.ListFilter) *[]string
}{
	{"city", always, func(f *crmlead.ListFilter) *[]string { return &f.Cities }},
	{"district", always, func(f *crmlead.ListFilter) *[]string { return &f.Districts }},
	{"state", func(s string) bool { _, e := gststate.CurrentByCode(s); return e == nil }, func(f *crmlead.ListFilter) *[]string { return &f.States }},
	{"pincode", pincodeRE.MatchString, func(f *crmlead.ListFilter) *[]string { return &f.Pincodes }},
	{"business_type", always, func(f *crmlead.ListFilter) *[]string { return &f.BusinessTypes }},
	{"medicine_system", always, func(f *crmlead.ListFilter) *[]string { return &f.MedicineSystems }},
	{"product_range", always, func(f *crmlead.ListFilter) *[]string { return &f.ProductRanges }},
	{"dosage_form", always, func(f *crmlead.ListFilter) *[]string { return &f.DosageForms }},
	{"tag", always, func(f *crmlead.ListFilter) *[]string { return &f.Tags }},
}

// parseLeadSets reads the repeatable filters.
func parseLeadSets(q url.Values, f *crmlead.ListFilter) (err error) {
	if f.Stages, err = enumValues(q, "stage", crmlead.ParseStage); err != nil {
		return err
	}
	if f.Temperatures, err = enumValues(q, "temperature", crmlead.ParseTemperature); err != nil {
		return err
	}
	if f.Sources, err = enumValues(q, "source", crmlead.ParseSource); err != nil {
		return err
	}
	for _, tf := range textFilters {
		vs, err := anyOf(q, tf.key, tf.valid)
		if err != nil {
			return err
		}
		*tf.dst(f) = vs
	}
	f.Cities = crmlead.CityKeys(f.Cities)
	f.Tags = crmlead.NormalizeTags(f.Tags)
	if len(f.Cities) > crmlead.MaxCityFilter {
		return refusal(listquery.CodeTooManyValues, fmt.Sprintf("city: at most %d values", crmlead.MaxCityFilter))
	}
	return nil
}

// parseLeadSearch reads the search boxes: name, phone and GSTIN, one at a time.
func parseLeadSearch(q url.Values, f *crmlead.ListFilter) (err error) {
	if f.NameQuery, err = leadsList.PrefixQuery(q, "name", 1, 200); err != nil {
		return err
	}
	phone, err := leadsList.PhoneQuery(q, "phone")
	if err != nil {
		return err
	}
	if phone.Exact {
		f.PhoneExact = phone.Digits
	} else {
		f.PhonePrefix = phone.Digits
	}
	if f.GSTIN, err = leadsList.PrefixQuery(q, "gstin", 15, 15); err != nil {
		return err
	}
	if countNonEmpty(f.NameQuery, phone.Digits, f.GSTIN) > 1 {
		return refusal(listquery.CodeInvalidFilter, "name, phone and gstin are searched one at a time")
	}
	return nil
}

// parseLeadDays reads the date filters and the flags.
func parseLeadDays(q url.Values, r *listLeadsRequest) (err error) {
	for field, dst := range map[string]*listquery.DateRange{"created": &r.days.Created, "converted": &r.days.Converted, "last_contacted": &r.days.LastContacted} {
		if *dst, err = leadsList.ParseDateRange(q, field); err != nil {
			return err
		}
	}
	since, err := oneValue(leadsList, q, "not_contacted_since", func(s string) bool { _, e := time.Parse(time.DateOnly, s); return e == nil })
	if err != nil {
		return err
	}
	if since != "" {
		d, _ := time.Parse(time.DateOnly, since)
		r.days.NotContactedSince = &d
	}
	if r.days.FollowUp, err = oneValue(leadsList, q, "follow_up", func(s string) bool { return slices.Contains(query.FollowUpBuckets(), s) }); err != nil {
		return err
	}
	f := &r.filter
	for key, dst := range map[string]*bool{"has_phone": &f.HasPhone, "has_gst": &f.HasGST, "has_drug_licence": &f.HasDrugLicence} {
		if *dst, err = leadsList.Flag(q, key); err != nil {
			return err
		}
	}
	return nil
}

// parseLeadViews reads the list's own params: the customers' gaps, the handover batch and queue.
func parseLeadViews(q url.Values, r *listLeadsRequest) error {
	f := &r.filter
	if raw := strings.TrimSpace(q.Get("missing")); raw != "" {
		if !slices.Contains(crmlead.GapFields(), raw) {
			return &filterRefusal{code: errCodeInvalidMissingFilter, msg: "missing must be one of " + strings.Join(crmlead.GapFields(), ", ")}
		}
		f.Missing = raw
	}
	if raw := strings.TrimSpace(q.Get("handover")); raw != "" {
		canon, ok := authn.CanonicalID(raw)
		if !ok {
			return refusal(listquery.CodeInvalidFilter, "handover must be a UUID")
		}
		f.BatchID = canon
	}
	if status := strings.TrimSpace(q.Get("assignee_status")); status != "" {
		if status != "left" {
			return &filterRefusal{code: errCodeInvalidAssigneeStatus, msg: "assignee_status must be left"}
		}
		r.left = true
	}
	if r.owners.Unassigned && (f.BatchID != "" || r.left) {
		return refusal(listquery.CodeInvalidFilter, "owner=none cannot be combined with assignee_status or handover")
	}
	return nil
}

// parseListLeads reads the whole query through the sealed leads spec. Every refusal is a
// *listquery.Error or a pagination.ErrInvalidCursor (answered by httpanswer.ListQueryProblem), or a
// *filterRefusal for the list's own older params.
func parseListLeads(q url.Values, tid tenancy.ID) (listLeadsRequest, error) {
	var r listLeadsRequest
	for _, gone := range []string{"assignee", "unassigned"} {
		if _, ok := q[gone]; ok {
			return r, refusal(listquery.CodeInvalidFilter, gone+" is not a filter any more: use owner (owner=none for the unassigned pool) and team")
		}
	}
	var err error
	for _, parse := range []func() error{
		func() error { return parseLeadSets(q, &r.filter) },
		func() error { return parseLeadSearch(q, &r.filter) },
		func() error { return parseLeadDays(q, &r) },
		func() (err error) { r.owners, err = leadsList.Owners(q); return err },
		func() error { return parseLeadViews(q, &r) },
	} {
		if err = parse(); err != nil {
			return r, err
		}
	}
	opt, err := leadsList.ParseSortQueryFor(leadsView(r), q)
	if err != nil {
		return r, err
	}
	r.sort = opt.Sort
	if r.cursor, err = pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListCrmLeads, tid), r.sort.String(), opt.Kind); err != nil {
		return r, err
	}
	return r, nil
}

// leadsView names the view a request reads (listquery.ListSpec.ViewSorts); "" is the
// ordinary list, which offers every sort.
func leadsView(r listLeadsRequest) string {
	switch {
	case r.filter.BatchID != "":
		return "handover"
	case r.filter.Missing != "":
		return "missing"
	case r.owners.Unassigned:
		return "unassigned"
	case len(r.filter.Sources) == 1 && r.filter.Sources[0] == crmlead.SourceManual:
		return "manual"
	case len(r.filter.Sources) == 1 && r.filter.Sources[0] == crmlead.SourceImported:
		return "imported"
	}
	return ""
}

func countNonEmpty(ss ...string) int {
	n := 0
	for _, s := range ss {
		if s != "" {
			n++
		}
	}
	return n
}

// filterRefusal is a refused list param with the list's own older code.
type filterRefusal struct{ code, msg string }

func (e *filterRefusal) Error() string { return e.msg }

func handleListLeads(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, ok := leadsListRequest(w, r, log, a)
		if !ok {
			return
		}
		page, err := a.Queries.ListLeads.Handle(r.Context(), q)
		if err != nil {
			log.ErrorContext(r.Context(), "crm: list leads", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListLeadsResponse{Items: make([]LeadDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: q.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, leadViewToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// leadsListRequest is the list's request as its query: the parser, the caller's scope and the handover
// queue. The export reads through it too. It writes the problem itself when it refuses.
func leadsListRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (q query.ListLeadsQuery, ok bool) {
	if _, ok := authn.ClaimsFromContext(r.Context()); !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return q, false
	}
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return q, false
	}
	tid := tenancy.ID(effTenant)
	params := r.URL.Query()
	pageSize, ok := httpanswer.PageSize(w, params.Get("page_size"))
	if !ok {
		return q, false
	}
	req, err := parseListLeads(params, tid)
	if err != nil {
		if fr, ok := errors.AsType[*filterRefusal](err); ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, fr.code, fr.msg)
			return q, false
		}
		if !httpanswer.ListQueryProblem(w, err) {
			log.ErrorContext(r.Context(), "crm: list leads query", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		}
		return q, false
	}
	// the caller's lead scope: the owner and team filters only ever narrow it
	scope, err := resolveScope(r.Context(), a)
	if err != nil {
		log.ErrorContext(r.Context(), "crm: lead scope unresolved", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		return q, false
	}
	q = query.ListLeadsQuery{TenantID: tid, Cursor: req.cursor, PageSize: pageSize, Sort: req.sort, Filter: req.filter, Scope: scope, Owners: req.owners, Days: req.days}
	if req.left {
		// the handover queue (ADR 0076 section 5.1): the leads of members who have left
		if q.Left, err = leftInScope(r.Context(), a, tid, scope); err != nil {
			log.ErrorContext(r.Context(), "crm: handover queue", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return q, false
		}
	}
	return q, true
}
