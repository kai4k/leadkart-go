package ports

import (
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// parseApproverQueue reads the approver queue's sort, cursor, page size and filters. It answers the 400 itself
// and returns false; the query still wants its Actor, and sort is what the answer echoes.
func parseApproverQueue(w http.ResponseWriter, r *http.Request, tid string) (command.ListDecidablePermissionRequestsQuery, string, bool) {
	none := command.ListDecidablePermissionRequestsQuery{}
	q := r.URL.Query()
	opt, err := permissionRequestsSpec.ParseSortQuery(q)
	if httpanswer.ListQueryProblem(w, err) {
		return none, "", false
	}
	cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListIdentityPermissionRequests, tid), opt.Sort.String(), opt.Kind)
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor,
			"cursor failed to decode; retry without it to fetch first page")
		return none, "", false
	}
	pageSize, ok := httpanswer.PageSize(w, q.Get("page_size"))
	if !ok {
		return none, "", false
	}
	requesters, err := permissionRequestsSpec.Members(q, permReqRequesterFilter)
	if httpanswer.ListQueryProblem(w, err) {
		return none, "", false
	}
	created, err := permissionRequestsSpec.ParseDateRange(q, "created")
	if httpanswer.ListQueryProblem(w, err) {
		return none, "", false
	}
	out := command.ListDecidablePermissionRequestsQuery{
		TenantID: tenant.ID(tid), Cursor: cursor, PageSize: pageSize,
		Created: created, NewestFirst: opt.Sort.Desc(),
	}
	for _, m := range requesters {
		out.Requesters = append(out.Requesters, membership.ID(m))
	}
	return out, opt.Sort.String(), true
}

// parseRequesterHistory reads the requester's own history: its sort, the cursor bound to that sort and the
// page size. It answers the 400 itself and returns false.
func parseRequesterHistory(w http.ResponseWriter, r *http.Request, tid string) (string, pagination.Cursor, int, bool) {
	none := pagination.Cursor{}
	q := r.URL.Query()
	opt, err := permissionRequestsSpec.ParseSortQueryFor(permReqRequesterView, q)
	if httpanswer.ListQueryProblem(w, err) {
		return "", none, 0, false
	}
	cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListIdentityMyPermissionRequests, tid), opt.Sort.String(), opt.Kind)
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor,
			"cursor failed to decode; retry without it to fetch first page")
		return "", none, 0, false
	}
	pageSize, ok := httpanswer.PageSize(w, q.Get("page_size"))
	if !ok {
		return "", none, 0, false
	}
	return opt.Sort.String(), cursor, pageSize, true
}
