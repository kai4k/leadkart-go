package ports

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
)

// savedViewCaller is the signed-in member; member is empty under a support session or another
// company's scope, which owns no views.
type savedViewCaller struct {
	tenant tenancy.ID
	member memberid.ID
}

func readSavedViewCaller(w http.ResponseWriter, r *http.Request) (savedViewCaller, bool) {
	tid, ok := tenancy.FromContext(r.Context())
	if !ok || tid == "" {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
		return savedViewCaller{}, false
	}
	return savedViewCaller{tenant: tenancy.ID(tid), member: memberid.ID(authn.ActorMembershipID(r.Context()))}, true
}

// savedViewWriter is readSavedViewCaller for a write, which needs a member of the company.
func savedViewWriter(w http.ResponseWriter, r *http.Request) (savedViewCaller, bool) {
	c, ok := readSavedViewCaller(w, r)
	if !ok {
		return c, false
	}
	if c.member.IsZero() {
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, "only a member of this company saves views")
		return c, false
	}
	return c, true
}

func parseSavedViewIDPath(w http.ResponseWriter, r *http.Request) (savedview.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("viewId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidSavedViewID, "viewId path parameter must be a UUID")
		return "", false
	}
	return savedview.ID(id), true
}

func readSavedViews(ctx context.Context, a app.Application, c savedViewCaller, listKey string) (SavedViewListDto, error) {
	views, err := a.Queries.SavedViews.Handle(ctx, query.SavedViewsQuery{TenantID: c.tenant, Viewer: c.member, ListKey: listKey})
	if err != nil {
		return SavedViewListDto{}, err
	}
	items := make([]SavedViewDto, len(views))
	for i, v := range views {
		items[i] = SavedViewDto{
			ID: v.ID.String(), Name: v.Name, Visibility: string(v.Visibility), Mine: v.Mine, IsDefault: v.IsDefault,
			Payload: json.RawMessage(v.Payload), CreatedByMembershipID: v.Owner.String(),
			UpdatedAt: v.UpdatedAt.UTC().Format(time.RFC3339Nano),
			Alerts:    v.Alerts,
		}
	}
	return SavedViewListDto{Items: items}, nil
}

// writeSavedViewError maps a saved-view refusal onto its status and code.
func writeSavedViewError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	switch {
	case errors.Is(err, savedview.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeSavedViewNotFound, "")
	case errors.Is(err, savedview.ErrNameTaken):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeViewNameTaken, "")
	case errors.Is(err, savedview.ErrUnknownList):
		writeInvalid(w, ErrCodeUnknownList, err)
	case errors.Is(err, savedview.ErrInvalidName):
		writeInvalid(w, ErrCodeInvalidName, err)
	case errors.Is(err, savedview.ErrInvalidVisibility):
		writeInvalid(w, ErrCodeInvalidVisibility, err)
	case errors.Is(err, savedview.ErrInvalidPayload):
		writeInvalid(w, ErrCodeInvalidPayload, err)
	case errors.Is(err, savedview.ErrPayloadTooLarge):
		writeInvalid(w, ErrCodePayloadTooLarge, err)
	case errors.Is(err, savedview.ErrTooManyViews):
		writeInvalid(w, ErrCodeTooManyViews, err)
	case errors.Is(err, savedview.ErrNotAlertable):
		writeInvalid(w, ErrCodeViewNotAlertable, err)
	default:
		log.ErrorContext(r.Context(), "saved view request failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

// answerSavedViews writes the list the GET serves (ADR 0074).
func answerSavedViews(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, c savedViewCaller, listKey string) {
	dto, err := readSavedViews(r.Context(), a, c, listKey)
	if err != nil {
		writeSavedViewError(w, r, log, err)
		return
	}
	page := pagination.FirstPage(dto.Items, 0)
	httpanswer.WriteJSON(w, http.StatusOK, SavedViewListDto{Items: page.Items, HasMore: page.HasMore})
}

// handleListSavedViews serves GET /api/v1/saved-views?list_key=.
func handleListSavedViews(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := readSavedViewCaller(w, r)
		if !ok {
			return
		}
		size, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
		if !ok {
			return
		}
		dto, err := readSavedViews(r.Context(), a, c, r.URL.Query().Get("list_key"))
		if err != nil {
			writeSavedViewError(w, r, log, err)
			return
		}
		page := pagination.FirstPage(dto.Items, size)
		httpanswer.WriteJSON(w, http.StatusOK, SavedViewListDto{Items: page.Items, HasMore: page.HasMore})
	})
}

// handleCreateSavedView serves POST /api/v1/saved-views.
func handleCreateSavedView(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := savedViewWriter(w, r)
		if !ok {
			return
		}
		var req CreateSavedViewRequest
		if !decodeFullBody(w, r, &req) {
			return
		}
		id, err := a.Commands.SavedViews.Create(r.Context(), command.CreateSavedViewCommand{
			TenantID: c.tenant, Actor: c.member, ListKey: req.ListKey, Name: req.Name,
			Visibility: req.Visibility, Payload: req.Payload, Alerts: req.Alerts,
		})
		if err != nil {
			writeSavedViewError(w, r, log, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, SavedViewCreatedDto{ID: id.String()})
	})
}

// handleUpdateSavedView serves PATCH /api/v1/saved-views/{viewId}.
func handleUpdateSavedView(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := savedViewWriter(w, r)
		if !ok {
			return
		}
		id, ok := parseSavedViewIDPath(w, r)
		if !ok {
			return
		}
		var req UpdateSavedViewRequest
		if !decodeOptionalBody(w, r, &req) {
			return
		}
		err := a.Commands.SavedViews.Update(r.Context(), command.UpdateSavedViewCommand{
			TenantID: c.tenant, Actor: c.member, ViewID: id, Name: req.Name, Visibility: req.Visibility, Payload: req.Payload, Alerts: req.Alerts,
		})
		if err != nil {
			writeSavedViewError(w, r, log, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// handleArchiveSavedView serves POST /api/v1/saved-views/{viewId}/archivals: the view's owner,
// or a company admin.
func handleArchiveSavedView(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := savedViewWriter(w, r)
		if !ok {
			return
		}
		id, ok := parseSavedViewIDPath(w, r)
		if !ok {
			return
		}
		err := a.Commands.SavedViews.Archive(r.Context(), command.ArchiveSavedViewCommand{
			TenantID: c.tenant, Actor: c.member, ViewID: id,
			ActorIsAdmin: authn.Satisfies(r.Context(), permission.IdentityPermissions.Meta.TenantAdmin),
		})
		if err != nil {
			writeSavedViewError(w, r, log, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// handleSetDefaultSavedView serves PUT /api/v1/saved-view-defaults and answers the
// list as the GET does.
func handleSetDefaultSavedView(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := savedViewWriter(w, r)
		if !ok {
			return
		}
		var req SetDefaultSavedViewRequest
		if !decodeFullBody(w, r, &req) {
			return
		}
		var viewID savedview.ID
		if req.ViewID != nil {
			id, ok := authn.CanonicalID(*req.ViewID)
			if !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidSavedViewID, "view_id must be a UUID or null")
				return
			}
			viewID = savedview.ID(id)
		}
		listKey := req.ListKey
		if err := a.Commands.SavedViews.SetDefault(r.Context(), command.SetDefaultSavedViewCommand{
			TenantID: c.tenant, Actor: c.member, ListKey: listKey, ViewID: viewID,
		}); err != nil {
			writeSavedViewError(w, r, log, err)
			return
		}
		answerSavedViews(w, r, log, a, c, listKey)
	})
}
