package ports

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
)

// EnterStockCountRequest is the body of PUT /v1/inventory/stock-counts/{id}/lines.
type EnterStockCountRequest struct {
	Lines []StockCountEntryRequest `json:"lines"`
}

// StockCountEntryRequest is what was found of one batch. Counted is required: an omitted value is not zero.
type StockCountEntryRequest struct {
	BatchID string `json:"batch_id"`
	Counted *int64 `json:"counted"`
}

// ReturnStockCountRequest is the body of POST .../{id}/reject.
type ReturnStockCountRequest struct {
	Reason string `json:"reason"`
}

// CreatedStockCountResponse names the new count.
type CreatedStockCountResponse struct {
	ID string `json:"id"`
}

// StockCountLineDto is one batch of a count.
type StockCountLineDto struct {
	Batch   StockChangeBatchDto   `json:"batch"`
	Product StockChangeProductDto `json:"product"`
	// OnHand is what the books hold now.
	OnHand int64 `json:"on_hand"`
	// SystemQty, Counted and Difference are absent until a quantity is entered.
	SystemQty  *int64 `json:"system_qty,omitzero"`
	Counted    *int64 `json:"counted,omitzero"`
	Difference *int64 `json:"difference,omitzero"`
	// Moved: stock moved after the quantity was entered; only on a count not yet closed.
	Moved bool `json:"moved"`
}

// StockCountDto is one stock count. Lines is absent from the list.
type StockCountDto struct {
	// Version is the row's write count: a form keeps it to tell that the record changed.
	Version         int64               `json:"version"`
	ID              string              `json:"id"`
	State           string              `json:"state"`
	LineCount       int64               `json:"line_count"`
	CountedCount    int64               `json:"counted_count"`
	DifferenceCount int64               `json:"difference_count"`
	StartedByName   string              `json:"started_by_name"`
	StartedAt       time.Time           `json:"started_at"`
	SubmittedByName string              `json:"submitted_by_name,omitzero"`
	SubmittedByMe   bool                `json:"submitted_by_me"`
	SubmittedAt     time.Time           `json:"submitted_at,omitzero"`
	PostedByName    string              `json:"posted_by_name,omitzero"`
	PostedAt        time.Time           `json:"posted_at,omitzero"`
	CancelledByName string              `json:"cancelled_by_name,omitzero"`
	CancelledAt     time.Time           `json:"cancelled_at,omitzero"`
	ReturnReason    string              `json:"return_reason,omitzero"`
	Lines           []StockCountLineDto `json:"lines,omitzero"`
	// Reversible is whether a posted count can still be taken back.
	Reversible bool `json:"reversible"`
}

// ListStockCountsResponse is one page of counts.
type ListStockCountsResponse struct {
	Items      []StockCountDto `json:"items"`
	HasMore    bool            `json:"has_more"`
	NextCursor string          `json:"next_cursor,omitzero"`
}

func stockCountDto(ctx context.Context, v query.StockCountView) StockCountDto {
	c, _ := authn.ClaimsFromContext(ctx)
	d := StockCountDto{
		ID: v.ID, Version: v.Version, State: v.State, LineCount: v.LineCount, CountedCount: v.CountedCount, DifferenceCount: v.DifferenceCount,
		StartedByName: v.StartedByName, StartedAt: v.StartedAt,
		SubmittedByName: v.SubmittedByName, SubmittedByMe: c != nil && v.SubmittedBy != "" && c.MembershipID == v.SubmittedBy, SubmittedAt: v.SubmittedAt,
		PostedByName: v.PostedByName, PostedAt: v.PostedAt, CancelledByName: v.CancelledByName, CancelledAt: v.CancelledAt,
		ReturnReason: v.ReturnReason, Reversible: v.Reversible,
	}
	if v.Lines == nil {
		return d
	}
	d.Lines = make([]StockCountLineDto, len(v.Lines))
	for i, l := range v.Lines {
		line := StockCountLineDto{
			Batch:   StockChangeBatchDto{ID: l.BatchID, Number: l.BatchNumber},
			Product: StockChangeProductDto{ID: l.ProductID, Name: l.ProductName, SKU: l.SKU},
			OnHand:  l.OnHand, SystemQty: l.SystemQty, Counted: l.Counted, Moved: l.Moved,
		}
		if !l.ExpiryDate.IsZero() {
			line.Batch.ExpiryDate = l.ExpiryDate.Format(time.DateOnly)
		}
		if l.SystemQty != nil && l.Counted != nil {
			line.Difference = new(*l.Counted - *l.SystemQty)
		}
		d.Lines[i] = line
	}
	return d
}

func handleStartStockCount(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		c, signedIn := authn.ClaimsFromContext(r.Context())
		if !ok || !signedIn {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, err := a.Commands.StartStockCount.Handle(r.Context(), command.StartStockCountCommand{
			TenantID: tenancy.ID(effTenant), ActorID: memberid.ID(c.MembershipID),
		})
		if err != nil {
			writeStockCountError(w, r, log, "start stock count failed", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedStockCountResponse{ID: id.String()})
	})
}

func handleListStockCounts(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		q := r.URL.Query()
		cursor, err := pagination.Decode(q.Get("cursor"), pagination.BindTenant(pagination.ListInventoryStockCounts, effTenant))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "invalid cursor")
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		page, err := a.Queries.ListStockCounts.Handle(r.Context(), query.ListStockCountsQuery{
			TenantID: tenancy.ID(effTenant), State: stockcount.State(strings.TrimSpace(q.Get("state"))), Cursor: cursor, PageSize: size,
		})
		if errors.Is(err, stockcount.ErrInvalid) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, err.Error())
			return
		}
		if err != nil {
			writeStockCountError(w, r, log, "list stock counts failed", err)
			return
		}
		items := make([]StockCountDto, 0, len(page.Items))
		for _, v := range page.Items {
			items = append(items, stockCountDto(r.Context(), v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListStockCountsResponse{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor})
	})
}

func handleGetStockCount(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parsePathUUID(w, r, "countId")
		if !ok {
			return
		}
		v, err := a.Queries.GetStockCount.Handle(r.Context(), query.GetStockCountQuery{TenantID: tenancy.ID(effTenant), ID: stockcount.ID(id.String())})
		if err != nil {
			writeStockCountError(w, r, log, "get stock count failed", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, stockCountDto(r.Context(), v))
	})
}

func handleEnterStockCount(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		c, signedIn := authn.ClaimsFromContext(r.Context())
		if !ok || !signedIn {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parsePathUUID(w, r, "countId")
		if !ok {
			return
		}
		var req EnterStockCountRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		entries := make([]command.CountEntry, len(req.Lines))
		for i, l := range req.Lines {
			batchID, ok := httpanswer.QueryID(w, "batch_id", l.BatchID)
			if !ok {
				return
			}
			if l.Counted == nil {
				httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, fmt.Sprintf("lines[%d].counted is required", i))
				return
			}
			entries[i] = command.CountEntry{BatchID: batch.ID(batchID), Counted: *l.Counted}
		}
		tid, cid := tenancy.ID(effTenant), stockcount.ID(id.String())
		err := a.Commands.EnterStockCount.Handle(r.Context(), command.EnterStockCountCommand{TenantID: tid, ActorID: memberid.ID(c.MembershipID), ID: cid, Entries: entries})
		answerStockCount(w, r, log, a, tid, cid, "enter stock count failed", err)
	})
}

func handleDecideStockCount(log *slog.Logger, a app.Application, decision command.StockCountDecision) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		c, signedIn := authn.ClaimsFromContext(r.Context())
		if !ok || !signedIn {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parsePathUUID(w, r, "countId")
		if !ok {
			return
		}
		tid, cid := tenancy.ID(effTenant), stockcount.ID(id.String())
		cmd := command.DecideStockCountCommand{TenantID: tid, ActorID: memberid.ID(c.MembershipID), ID: cid, Decision: decision}
		if decision == command.ReturnStockCount {
			var req ReturnStockCountRequest
			if !decodeStrict(w, r, &req) {
				return
			}
			cmd.Reason = req.Reason
		}
		err := a.Commands.DecideStockCount.Handle(r.Context(), cmd)
		answerStockCount(w, r, log, a, tid, cid, "decide stock count failed", err)
	})
}

// answerStockCount answers a change with the count as it now stands.
func answerStockCount(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID, id stockcount.ID, what string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[StockCountDto]{
		Log: log, What: "read stock count after change", Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { writeStockCountError(w, r, log, what, err) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Inventory.Stock.Read) ||
				authn.Satisfies(ctx, permission.IdentityPermissions.Inventory.Stock.Manage) ||
				authn.Satisfies(ctx, permission.IdentityPermissions.Inventory.Stock.Approve)
		},
		Read: func(ctx context.Context) (StockCountDto, error) {
			v, err := a.Queries.GetStockCount.Handle(ctx, query.GetStockCountQuery{TenantID: tid, ID: id})
			if err != nil {
				return StockCountDto{}, err
			}
			return stockCountDto(ctx, v), nil
		},
		Hidden:    func(err error) bool { return errors.Is(err, stockcount.ErrNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

func writeStockCountError(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) {
	switch {
	case errors.Is(err, stockcount.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, "stock count not found")
	case errors.Is(err, stockcount.ErrLineNotFound), errors.Is(err, batch.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeNotFound, err.Error())
	case errors.Is(err, stockcount.ErrOwnCount):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeOwnRequest, err.Error())
	case errors.Is(err, stockcount.ErrWrongState):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeCountWrongState, err.Error())
	case errors.Is(err, stockcount.ErrInProgress):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeCountInProgress, err.Error())
	case errors.Is(err, batch.ErrInsufficientStock), errors.Is(err, batch.ErrInsufficientFree):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeInsufficientStock, err.Error())
	case errors.Is(err, stockcount.ErrInvalid), errors.Is(err, batch.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, err.Error())
	default:
		log.ErrorContext(r.Context(), what, "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}
