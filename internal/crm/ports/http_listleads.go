package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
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

// oneValue reads a filter that takes a single value of a closed set.
func oneValue(q url.Values, key string, valid func(string) bool) (string, error) {
	vs, err := leadsList.Multi(q, key, valid)
	if err != nil || len(vs) == 0 {
		return "", err
	}
	if len(vs) > 1 {
		return "", refusal(listquery.CodeInvalidFilter, key+": one value")
	}
	return vs[0], nil
}

// parseListLeads reads the whole query through the sealed leads spec. Every refusal is a
// *listquery.Error or a pagination.ErrInvalidCursor (answered by httpanswer.ListQueryProblem), or a
// *filterRefusal for the list's own older params.
func parseListLeads(q url.Values) (listLeadsRequest, error) {
	var r listLeadsRequest
	for _, gone := range []string{"assignee", "unassigned"} {
		if _, ok := q[gone]; ok {
			return r, refusal(listquery.CodeInvalidFilter, gone+" is not a filter any more: use owner (owner=none for the unassigned pool) and team")
		}
	}
	var err error
	f := &r.filter
	if vs, err := anyOf(q, "stage", func(s string) bool { _, e := crmlead.ParseStage(s); return e == nil }); err != nil {
		return r, err
	} else {
		for _, v := range vs {
			st, _ := crmlead.ParseStage(v)
			f.Stages = append(f.Stages, st)
		}
	}
	if vs, err := anyOf(q, "temperature", func(s string) bool { _, e := crmlead.ParseTemperature(s); return e == nil }); err != nil {
		return r, err
	} else {
		for _, v := range vs {
			t, _ := crmlead.ParseTemperature(v)
			f.Temperatures = append(f.Temperatures, t)
		}
	}
	if vs, err := anyOf(q, "source", func(s string) bool { _, e := crmlead.ParseSource(s); return e == nil }); err != nil {
		return r, err
	} else {
		for _, v := range vs {
			s, _ := crmlead.ParseSource(v)
			f.Sources = append(f.Sources, s)
		}
	}
	if f.Cities, err = anyOf(q, "city", always); err != nil {
		return r, err
	}
	if f.Districts, err = anyOf(q, "district", always); err != nil {
		return r, err
	}
	if f.States, err = anyOf(q, "state", func(s string) bool { _, e := gststate.CurrentByCode(s); return e == nil }); err != nil {
		return r, err
	}
	if f.Pincodes, err = anyOf(q, "pincode", pincodeRE.MatchString); err != nil {
		return r, err
	}
	if f.BusinessTypes, err = anyOf(q, "business_type", always); err != nil {
		return r, err
	}
	if f.MedicineSystems, err = anyOf(q, "medicine_system", always); err != nil {
		return r, err
	}
	if f.ProductRanges, err = anyOf(q, "product_range", always); err != nil {
		return r, err
	}
	if f.DosageForms, err = anyOf(q, "dosage_form", always); err != nil {
		return r, err
	}
	if f.NameQuery, err = leadsList.PrefixQuery(q, "name", 1, 200); err != nil {
		return r, err
	}
	phone, err := leadsList.PhoneQuery(q, "phone")
	if err != nil {
		return r, err
	}
	if phone.Exact {
		f.PhoneExact = phone.Digits
	} else {
		f.PhonePrefix = phone.Digits
	}
	if f.GSTIN, err = leadsList.PrefixQuery(q, "gstin", 15, 15); err != nil {
		return r, err
	}
	if asked := countNonEmpty(f.NameQuery, phone.Digits, f.GSTIN); asked > 1 {
		return r, refusal(listquery.CodeInvalidFilter, "name, phone and gstin are searched one at a time")
	}
	for field, dst := range map[string]*listquery.DateRange{"created": &r.days.Created, "converted": &r.days.Converted, "last_contacted": &r.days.LastContacted} {
		if *dst, err = leadsList.ParseDateRange(q, field); err != nil {
			return r, err
		}
	}
	since, err := oneValue(q, "not_contacted_since", func(s string) bool { _, e := time.Parse(time.DateOnly, s); return e == nil })
	if err != nil {
		return r, err
	}
	if since != "" {
		d, _ := time.Parse(time.DateOnly, since)
		r.days.NotContactedSince = &d
	}
	if r.days.FollowUp, err = oneValue(q, "follow_up", func(s string) bool { return slices.Contains(query.FollowUpBuckets(), s) }); err != nil {
		return r, err
	}
	for key, dst := range map[string]*bool{"has_phone": &f.HasPhone, "has_gst": &f.HasGST, "has_drug_licence": &f.HasDrugLicence} {
		if *dst, err = leadsList.Flag(q, key); err != nil {
			return r, err
		}
	}
	if r.owners, err = leadsList.Owners(q); err != nil {
		return r, err
	}
	// the views of the list's own params
	if raw := strings.TrimSpace(q.Get("missing")); raw != "" {
		if !slices.Contains(crmlead.GapFields(), raw) {
			return r, &filterRefusal{code: errCodeInvalidMissingFilter, msg: "missing must be one of " + strings.Join(crmlead.GapFields(), ", ")}
		}
		f.Missing = raw
	}
	if raw := strings.TrimSpace(q.Get("handover")); raw != "" {
		canon, ok := authn.CanonicalID(raw)
		if !ok {
			return r, refusal(listquery.CodeInvalidFilter, "handover must be a UUID")
		}
		f.BatchID = canon
	}
	if status := strings.TrimSpace(q.Get("assignee_status")); status != "" {
		if status != "left" {
			return r, &filterRefusal{code: errCodeInvalidAssigneeStatus, msg: "assignee_status must be left"}
		}
		r.left = true
	}
	if r.owners.Unassigned && (f.BatchID != "" || r.left) {
		return r, refusal(listquery.CodeInvalidFilter, "owner=none cannot be combined with assignee_status or handover")
	}
	opt, err := leadsList.ParseSortQueryFor(leadsView(r), q)
	if err != nil {
		return r, err
	}
	r.sort = opt.Sort
	if r.cursor, err = pagination.DecodeFor(q.Get("cursor"), r.sort.String(), opt.Kind); err != nil {
		return r, err
	}
	return r, nil
}

// leadsView names the statement of its own a request reads (listquery.ListSpec.ViewSorts); "" is the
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
		if _, ok := authn.ClaimsFromContext(r.Context()); !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenant.ID(effTenant)
		params := r.URL.Query()
		pageSize, ok := httpanswer.PageSize(w, params.Get("page_size"))
		if !ok {
			return
		}
		req, err := parseListLeads(params)
		if err != nil {
			if fr, ok := errors.AsType[*filterRefusal](err); ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, fr.code, fr.msg)
				return
			}
			if !httpanswer.ListQueryProblem(w, err) {
				log.ErrorContext(r.Context(), "crm: list leads query", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			}
			return
		}
		// the caller's lead scope: the owner and team filters only ever narrow it
		scope, err := resolveScope(r.Context(), a)
		if err != nil {
			log.ErrorContext(r.Context(), "crm: lead scope unresolved", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		q := query.ListLeadsQuery{TenantID: tid, Cursor: req.cursor, PageSize: pageSize, Sort: req.sort, Filter: req.filter, Scope: scope, Owners: req.owners, Days: req.days}
		if req.left {
			// the handover queue (ADR 0076 section 5.1): the leads of members who have left
			if q.Left, err = leftInScope(r.Context(), a, tid, scope); err != nil {
				log.ErrorContext(r.Context(), "crm: handover queue", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
				return
			}
		}
		page, err := a.Queries.ListLeads.Handle(r.Context(), q)
		if err != nil {
			log.ErrorContext(r.Context(), "crm: list leads", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListLeadsResponse{Items: make([]LeadDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: req.sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, leadViewToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
