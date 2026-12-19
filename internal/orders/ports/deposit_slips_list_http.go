package ports

import (
	"log/slog"
	"net/http"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

var slipStates = []string{string(depositslip.StateDraft), string(depositslip.StateDeposited)}

// parseDepositSlipList reads the slip list's parameters (all but the tenant). It answers 400 (ProblemDetails with a code
// naming the parameter) and reports false on the first bad one.
func parseDepositSlipList(w http.ResponseWriter, r *http.Request, log *slog.Logger, bind pagination.Binding) (query.ListDepositSlipsPageQuery, bool) {
	q := r.URL.Query()
	var p query.ListDepositSlipsPageQuery
	refused := func(err error) bool {
		if err == nil {
			return false
		}
		if !httpanswer.ListQueryProblem(w, err) {
			internal(w, log, r, "parse list query", err)
		}
		return true
	}
	opt, err := depositSlipsSpec.ParseSortQuery(q)
	if refused(err) {
		return p, false
	}
	p.Cursor, err = pagination.DecodeFor(q.Get("cursor"), bind, opt.Sort.String(), opt.Kind)
	if refused(err) {
		return p, false
	}
	var ok bool
	if p.PageSize, ok = httpanswer.PageSize(w, q.Get("page_size")); !ok {
		return p, false
	}
	p.Filter.BankAccountIDs, err = depositSlipsSpec.Multi(q, "bank_account", func(v string) bool {
		_, isID := authn.CanonicalID(v)
		return isID
	})
	if refused(err) {
		return p, false
	}
	p.Filter.States, err = depositSlipsSpec.Multi(q, "state", func(v string) bool { return slices.Contains(slipStates, v) })
	if refused(err) {
		return p, false
	}
	made, err := depositSlipsSpec.ParseDateRange(q, "date")
	if refused(err) {
		return p, false
	}
	p.Made = query.PlacedDays{From: made.From, To: made.To}
	if p.Filter.NumberSeq, ok = parseNumberSeq(w, q, depositSlipsSpec, documentnumber.KindDepositSlip, refused); !ok {
		return p, false
	}
	return p, true
}
