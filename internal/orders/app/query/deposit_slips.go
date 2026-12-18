package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// DepositSlipView is one slip as the list and the detail show it. The detail carries its cheques.
type DepositSlipView struct {
	ID            string
	NumberDisplay string // DS-0007
	BankAccountID string
	BankLabel     string
	State         string
	DepositOn     *time.Time
	ChequeCount   int
	TotalPaise    int64
	CreatedAt     time.Time
	UpdatedAt     time.Time
	Cheques       []DepositSlipChequeView
}

// DepositSlipChequeView is a cheque on a slip, with what a printed slip shows of it.
type DepositSlipChequeView struct {
	ChequeID    string
	Number      string
	DraweeBank  string
	DrawerName  string
	ChequeDate  time.Time
	State       string
	AmountPaise int64
}

// DepositSlipReader is the read side of the slips, declared with its consumer.
type DepositSlipReader interface {
	// ListPage returns slips newest first after cursor, at most limit, each with its cheque count and total.
	ListPage(ctx context.Context, tenantID tenant.ID, cursor pagination.Cursor, limit int) ([]DepositSlipView, error)
	// Cheques returns the cheques of one slip, oldest cheque date first.
	Cheques(ctx context.Context, tenantID tenant.ID, slipID depositslip.ID) ([]DepositSlipChequeView, error)
}

// ListDepositSlipsPageQuery is the cursor-paginated list of slips.
type ListDepositSlipsPageQuery struct {
	TenantID tenant.ID
	Cursor   pagination.Cursor
	PageSize int
}

// ListDepositSlipsPageHandler returns a keyset page of slips, newest first.
type ListDepositSlipsPageHandler struct {
	rows DepositSlipReader
}

// NewListDepositSlipsPageHandler wires the handler.
func NewListDepositSlipsPageHandler(rows DepositSlipReader) ListDepositSlipsPageHandler {
	if rows == nil {
		panic("query: NewListDepositSlipsPageHandler reader required")
	}
	return ListDepositSlipsPageHandler{rows: rows}
}

// Handle reads one page (one row more than the page holds, for HasMore).
func (h ListDepositSlipsPageHandler) Handle(ctx context.Context, q ListDepositSlipsPageQuery) (pagination.Page[DepositSlipView], error) {
	if q.TenantID.IsZero() {
		return pagination.Page[DepositSlipView]{}, errors.New("orders list_deposit_slips: tenant id required")
	}
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.rows.ListPage(ctx, q.TenantID, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[DepositSlipView]{}, fmt.Errorf("orders list_deposit_slips: %w", err)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListOrdersDepositSlips, q.TenantID), func(v DepositSlipView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.CreatedAt, ID: v.ID}
	})
	if err != nil {
		return pagination.Page[DepositSlipView]{}, err
	}
	if page.Items == nil {
		page.Items = []DepositSlipView{}
	}
	return page, nil
}

// GetDepositSlipHandler reads one slip with its cheques.
type GetDepositSlipHandler struct {
	slips DepositSlipLoader
	rows  DepositSlipReader
}

// NewGetDepositSlipHandler wires the handler.
func NewGetDepositSlipHandler(slips DepositSlipLoader, rows DepositSlipReader) GetDepositSlipHandler {
	if slips == nil || rows == nil {
		panic("query: NewGetDepositSlipHandler slips and reader required")
	}
	return GetDepositSlipHandler{slips: slips, rows: rows}
}

// GetDepositSlipQuery selects one slip.
type GetDepositSlipQuery struct {
	TenantID tenant.ID
	SlipID   depositslip.ID
}

// Handle returns the slip or [depositslip.ErrNotFound].
func (h GetDepositSlipHandler) Handle(ctx context.Context, q GetDepositSlipQuery) (DepositSlipView, error) {
	s, err := h.slips.GetByID(ctx, q.TenantID, q.SlipID)
	if err != nil {
		return DepositSlipView{}, fmt.Errorf("orders get_deposit_slip: %w", err)
	}
	cheques, err := h.rows.Cheques(ctx, q.TenantID, q.SlipID)
	if err != nil {
		return DepositSlipView{}, fmt.Errorf("orders get_deposit_slip: cheques: %w", err)
	}
	return DepositSlipView{
		ID: s.ID().String(), NumberDisplay: documentnumber.Format(documentnumber.KindDepositSlip, s.NumberSeq()), BankAccountID: s.BankAccountID(),
		BankLabel: s.BankLabel(), State: string(s.State()), DepositOn: s.DepositOn(), ChequeCount: len(s.Lines()), TotalPaise: s.TotalPaise(),
		CreatedAt: s.CreatedAt(), UpdatedAt: s.UpdatedAt(), Cheques: cheques,
	}, nil
}
