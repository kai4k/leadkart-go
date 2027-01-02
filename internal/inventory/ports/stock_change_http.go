package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// RequestStockChangeRequest is the body of POST /v1/inventory/adjustment-requests.
type RequestStockChangeRequest struct {
	BatchID   string `json:"batch_id"`
	Type      string `json:"type"`
	Direction string `json:"direction,omitzero"`
	Quantity  int64  `json:"quantity"`
	Reason    string `json:"reason"`
	// TargetBatchID is the right batch of a rebatch; required for it, refused otherwise.
	TargetBatchID string `json:"target_batch_id,omitzero"`
}

// RejectStockChangeRequest is the body of POST .../{id}/reject.
type RejectStockChangeRequest struct {
	Reason string `json:"reason"`
}

// StockChangeBatchDto is the batch a request is about.
type StockChangeBatchDto struct {
	ID         string `json:"id"`
	Number     string `json:"number"`
	ExpiryDate string `json:"expiry_date,omitzero"`
}

// StockChangeProductDto is the product a request is about.
type StockChangeProductDto struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	SKU  string `json:"sku"`
}

// StockChangeDto is one request to move stock by hand.
type StockChangeDto struct {
	// Version is the row's write count: a form keeps it to tell that the record changed.
	Version   int64                 `json:"version"`
	ID        string                `json:"id"`
	State     string                `json:"state"`
	Type      string                `json:"type"`
	Direction string                `json:"direction,omitzero"`
	Quantity  int64                 `json:"quantity"`
	Reason    string                `json:"reason"`
	Batch     StockChangeBatchDto   `json:"batch"`
	Product   StockChangeProductDto `json:"product"`
	// TargetBatch is the right batch of a rebatch.
	TargetBatch *StockChangeBatchDto `json:"target_batch,omitzero"`
	// ValueAtCostPaise is absent without a purchase price or purchase.bills.read.
	ValueAtCostPaise *int64    `json:"value_at_cost_paise,omitzero"`
	RequestedByName  string    `json:"requested_by_name"`
	RequestedByMe    bool      `json:"requested_by_me"`
	RequestedAt      time.Time `json:"requested_at"`
	DecidedByName    string    `json:"decided_by_name,omitzero"`
	DecidedAt        time.Time `json:"decided_at,omitzero"`
	DecisionReason   string    `json:"decision_reason,omitzero"`
	// ReversesMovement is the movement a reversal takes back.
	ReversesMovement *ReversedMovementDto `json:"reverses_movement,omitzero"`
	// MovementID is the ledger row the approval wrote; Reversible says it can still be asked back.
	MovementID string `json:"movement_id,omitzero"`
	Reversible bool   `json:"reversible"`
}

// ReversedMovementDto is the ledger row a reversal takes back.
type ReversedMovementDto struct {
	ID         string    `json:"id"`
	Type       string    `json:"type"`
	Quantity   int64     `json:"quantity"`
	OccurredAt time.Time `json:"occurred_at"`
}

// ListStockChangesResponse is one page of requests.
type ListStockChangesResponse struct {
	Items      []StockChangeDto `json:"items"`
	HasMore    bool             `json:"has_more"`
	NextCursor string           `json:"next_cursor,omitzero"`
}

const (
	boxToDecide = "to_decide"
	boxMine     = "mine"
)

type stockChangeAction string

const (
	approveStockChange  stockChangeAction = "approve"
	rejectStockChange   stockChangeAction = "reject"
	withdrawStockChange stockChangeAction = "withdraw"
)

func stockChangeDto(ctx context.Context, v query.StockChangeView) StockChangeDto {
	c, _ := authn.ClaimsFromContext(ctx)
	d := StockChangeDto{
		ID: v.ID, Version: v.Version, State: v.State, Type: v.Type, Direction: v.Direction, Quantity: v.Quantity, Reason: v.Reason,
		Batch:           StockChangeBatchDto{ID: v.BatchID, Number: v.BatchNumber},
		Product:         StockChangeProductDto{ID: v.ProductID, Name: v.ProductName, SKU: v.SKU},
		RequestedByName: v.RequestedByName, RequestedByMe: c != nil && c.MembershipID == v.RequestedBy, RequestedAt: v.RequestedAt,
		DecidedByName: v.DecidedByName, DecidedAt: v.DecidedAt, DecisionReason: v.DecisionReason,
		MovementID: v.MovementID, Reversible: v.Reversible,
	}
	if o := v.Reverses; o != nil {
		d.ReversesMovement = &ReversedMovementDto{ID: o.MovementID, Type: o.Type, Quantity: o.Quantity, OccurredAt: o.OccurredAt}
	}
	if !v.ExpiryDate.IsZero() {
		d.Batch.ExpiryDate = v.ExpiryDate.Format(time.DateOnly)
	}
	if v.TargetBatchID != "" {
		d.TargetBatch = &StockChangeBatchDto{ID: v.TargetBatchID, Number: v.TargetBatchNumber}
		if !v.TargetExpiryDate.IsZero() {
			d.TargetBatch.ExpiryDate = v.TargetExpiryDate.Format(time.DateOnly)
		}
	}
	if authn.Satisfies(ctx, permission.IdentityPermissions.Purchase.Bills.Read) {
		d.ValueAtCostPaise = v.ValueAtCostPaise
	}
	return d
}

func handleRequestStockChange(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		c, signedIn := authn.ClaimsFromContext(r.Context())
		if !ok || !signedIn {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		var req RequestStockChangeRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		batchID, ok := httpanswer.QueryID(w, "batch_id", req.BatchID)
		if !ok {
			return
		}
		var targetID string
		if req.TargetBatchID != "" {
			if targetID, ok = httpanswer.QueryID(w, "target_batch_id", req.TargetBatchID); !ok {
				return
			}
		}
		id, err := a.Commands.RequestStockChange.Handle(r.Context(), command.RequestStockChangeCommand{
			TenantID: tenancy.ID(effTenant), ActorID: memberid.ID(c.MembershipID), BatchID: batch.ID(batchID),
			Type: batch.MovementType(req.Type), Direction: batch.Direction(req.Direction), Quantity: req.Quantity, Reason: req.Reason,
			TargetBatchID: batch.ID(targetID),
		})
		if err != nil {
			writeStockChangeError(w, r, log, "request stock change failed", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedStockChangeResponse{ID: id.String()})
	})
}

// CreatedStockChangeResponse names the new request.
type CreatedStockChangeResponse struct {
	ID string `json:"id"`
}

func handleListStockChanges(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		c, signedIn := authn.ClaimsFromContext(r.Context())
		if !ok || !signedIn {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		q := r.URL.Query()
		box := q.Get("box")
		switch box {
		case boxMine, "":
		case boxToDecide:
			if !authn.Satisfies(r.Context(), permission.IdentityPermissions.Inventory.Stock.Approve) {
				httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, "")
				return
			}
		default:
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "box must be to_decide or mine")
			return
		}
		cursor, err := pagination.Decode(q.Get("cursor"), pagination.BindTenant(pagination.ListInventoryStockChanges, effTenant))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "invalid cursor")
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		page, err := a.Queries.ListStockChanges.Handle(r.Context(), query.ListStockChangesQuery{
			TenantID: tenancy.ID(effTenant), Caller: c.MembershipID, ToDecide: box == boxToDecide,
			State: stockchange.State(strings.TrimSpace(q.Get("state"))), Cursor: cursor, PageSize: size,
		})
		if errors.Is(err, stockchange.ErrInvalid) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, err.Error())
			return
		}
		if err != nil {
			writeStockChangeError(w, r, log, "list stock changes failed", err)
			return
		}
		items := make([]StockChangeDto, 0, len(page.Items))
		for _, v := range page.Items {
			items = append(items, stockChangeDto(r.Context(), v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListStockChangesResponse{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor})
	})
}

func handleGetStockChange(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parsePathUUID(w, r, "requestId")
		if !ok {
			return
		}
		v, err := a.Queries.GetStockChange.Handle(r.Context(), query.GetStockChangeQuery{TenantID: tenancy.ID(effTenant), ID: stockchange.ID(id.String())})
		if err != nil {
			writeStockChangeError(w, r, log, "get stock change failed", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, stockChangeDto(r.Context(), v))
	})
}

func handleDecideStockChange(log *slog.Logger, a app.Application, action stockChangeAction) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		c, signedIn := authn.ClaimsFromContext(r.Context())
		if !ok || !signedIn {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parsePathUUID(w, r, "requestId")
		if !ok {
			return
		}
		tid, cid := tenancy.ID(effTenant), stockchange.ID(id.String())
		cmd := command.DecideStockChangeCommand{TenantID: tid, ActorID: memberid.ID(c.MembershipID), ID: cid}
		switch action {
		case approveStockChange:
			cmd.Decision = command.ApproveStockChange
		case rejectStockChange:
			var req RejectStockChangeRequest
			if !decodeStrict(w, r, &req) {
				return
			}
			cmd.Decision, cmd.Reason = command.RejectStockChange, req.Reason
		case withdrawStockChange:
			cmd.Decision = command.WithdrawStockChange
		}
		err := a.Commands.DecideStockChange.Handle(r.Context(), cmd)
		httpanswer.Answer(w, r, httpanswer.Mutation[StockChangeDto]{
			Log: log, What: "read stock change after decision", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) {
				writeStockChangeError(w, r, log, "decide stock change failed", err)
			},
			MayRead: func(ctx context.Context) bool {
				return authn.Satisfies(ctx, permission.IdentityPermissions.Inventory.Stock.Read) ||
					authn.Satisfies(ctx, permission.IdentityPermissions.Inventory.Stock.Manage) ||
					authn.Satisfies(ctx, permission.IdentityPermissions.Inventory.Stock.Approve)
			},
			Read: func(ctx context.Context) (StockChangeDto, error) {
				v, err := a.Queries.GetStockChange.Handle(ctx, query.GetStockChangeQuery{TenantID: tid, ID: cid})
				if err != nil {
					return StockChangeDto{}, err
				}
				return stockChangeDto(ctx, v), nil
			},
			Hidden:    func(err error) bool { return errors.Is(err, stockchange.ErrNotFound) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

func writeStockChangeError(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) {
	if code := directionCode(err); code != "" {
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, code, err.Error())
		return
	}
	if completenesshttp.WriteProblem(w, err) { // stock out of a batch without its number or expiry
		return
	}
	switch {
	case errors.Is(err, batch.ErrBlocked):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeBatchBlocked, err.Error())
	case errors.Is(err, batch.ErrExpired):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeBatchExpired, err.Error())
	case errors.Is(err, stockchange.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "request not found")
	case errors.Is(err, batch.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "batch not found")
	case errors.Is(err, stockchange.ErrOwnRequest):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeOwnRequest, err.Error())
	case errors.Is(err, stockchange.ErrNotRequester):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, err.Error())
	case errors.Is(err, stockmovement.ErrNotReversible):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeNotReversible, err.Error())
	case errors.Is(err, stockmovement.ErrAlreadyReversed):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeAlreadyReversed, err.Error())
	case errors.Is(err, stockchange.ErrNotPending):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeRequestNotPending, err.Error())
	case errors.Is(err, batch.ErrInsufficientStock), errors.Is(err, batch.ErrInsufficientFree):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeInsufficientStock, err.Error())
	case errors.Is(err, batch.ErrInsufficientQuarantined):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeInsufficientQuarantined, err.Error())
	case errors.Is(err, stockchange.ErrNotSameProduct):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeNotSameProduct, err.Error())
	case errors.Is(err, stockchange.ErrInvalid), errors.Is(err, batch.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, err.Error())
	default:
		log.ErrorContext(r.Context(), what, "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}
