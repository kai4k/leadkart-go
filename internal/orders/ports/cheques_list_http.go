package ports

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
)

// maxBankQueryChars and chequeNumberDigits bound the `bank` and `number` prefixes.
const (
	maxBankQueryChars  = 100
	chequeNumberDigits = 6
)

// chequeList is a cheque register request in the shared list grammar (ADR 0089).
type chequeList struct {
	view           string
	sort           listquery.Sort
	cursor         pagination.Cursor
	pageSize       int
	customerLeadID string
	customer       string
	dated          listquery.DateRange
	amount         listquery.AmountRange
	bank, number   string // prefixes of the drawee key and the cheque number
}

// parseChequeList reads the register's parameters. It answers 400 (ProblemDetails with a code naming the parameter) and
// reports false on the first bad one.
func parseChequeList(w http.ResponseWriter, r *http.Request, log *slog.Logger, bind pagination.Binding) (chequeList, bool) {
	q := r.URL.Query()
	p := chequeList{view: strings.TrimSpace(q.Get("view"))}
	refused := func(err error) bool {
		if err == nil {
			return false
		}
		if !httpanswer.ListQueryProblem(w, err) {
			internal(w, log, r, "parse list query", err)
		}
		return true
	}
	if p.view != "" && !query.IsValidChequeView(p.view) {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidChequeView, "view is not a known cheque list")
		return p, false
	}
	opt, err := chequesSpec.ParseSortQueryFor(p.view, q)
	if refused(err) {
		return p, false
	}
	p.sort = opt.Sort
	p.cursor, err = pagination.DecodeFor(q.Get("cursor"), bind, opt.Sort.String(), opt.Kind)
	if refused(err) {
		return p, false
	}
	var ok bool
	if p.pageSize, ok = httpanswer.PageSize(w, q.Get("page_size")); !ok {
		return p, false
	}
	if p.customerLeadID, p.customer, ok = parseCustomerFilters(w, q); !ok {
		return p, false
	}
	p.dated, err = chequesSpec.ParseDateRange(q, "cheque")
	if refused(err) {
		return p, false
	}
	p.amount, err = chequesSpec.ParseAmountRange(q, "amount")
	if refused(err) {
		return p, false
	}
	bank, err := chequesSpec.PrefixQuery(q, "bank", 1, maxBankQueryChars)
	if refused(err) {
		return p, false
	}
	p.bank = cheque.DraweeKey(bank)
	p.number, err = chequesSpec.PrefixQuery(q, "number", 1, chequeNumberDigits)
	if refused(err) {
		return p, false
	}
	if strings.Trim(p.number, "0123456789") != "" {
		httpanswer.WriteProblem(w, http.StatusBadRequest, listquery.CodeInvalidFilter, "number: the first digits of a cheque number")
		return p, false
	}
	return p, true
}
