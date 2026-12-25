package ports

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/command"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/home/domain/memberlayout"
)

const (
	errCodeInvalidBody     = "invalid_body"
	errCodeInvalidLayout   = "invalid_layout"
	errCodeVersionConflict = "version_conflict"
)

// Layouts serves the member's own widget layouts; the composition root builds it.
type Layouts struct {
	Get   query.GetLayoutHandler
	Save  command.SaveLayoutHandler
	Reset command.ResetLayoutHandler
}

// SaveLayoutRequest is the PUT body: the whole layout and the version it was read at.
type SaveLayoutRequest struct {
	Lanes   [][]string `json:"lanes"`
	Hidden  []string   `json:"hidden"`
	Version int64      `json:"version"`
}

// AddLayoutRoutes registers the member's own widget layout. A layout is the caller's own: no
// permission beyond being signed in, and support sessions are refused by the session policy.
func AddLayoutRoutes(mux *http.ServeMux, log *slog.Logger, l Layouts, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	signedIn := authn.RequireFreshStamp(verifier, stampValidator)
	mux.Handle("GET /api/v1/home/layouts", authn.RejectTenantScope(signedIn(handleGetLayout(log, l))))
	mux.Handle("PUT /api/v1/home/layouts", authn.RejectTenantScope(signedIn(handleSaveLayout(log, l))))
	mux.Handle("POST /api/v1/home/layout-resets", authn.RejectTenantScope(signedIn(handleResetLayout(log, l))))
}

// layoutOwner is the caller and the Home kind asked for; on false the problem is written.
func layoutOwner(w http.ResponseWriter, r *http.Request) (query.GetLayoutQuery, bool) {
	tenantID, ok := authn.EffectiveTenantID(r.Context())
	member := authn.ActorMembershipID(r.Context())
	if !ok || member == "" {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return query.GetLayoutQuery{}, false
	}
	kind, err := query.ParseKind(r.URL.Query().Get("kind"))
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidKind, "kind must be owner, office, rep or accounts")
		return query.GetLayoutQuery{}, false
	}
	return query.GetLayoutQuery{TenantID: tenancy.ID(tenantID), MembershipID: member, Kind: kind}, true
}

func answerLayout(w http.ResponseWriter, log *slog.Logger, r *http.Request, l Layouts, q query.GetLayoutQuery) {
	v, err := l.Get.Handle(r.Context(), q)
	if err != nil {
		internal(w, log, r, "get layout", err)
		return
	}
	httpanswer.WriteJSON(w, http.StatusOK, v)
}

func handleGetLayout(log *slog.Logger, l Layouts) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q, ok := layoutOwner(w, r); ok {
			answerLayout(w, log, r, l, q)
		}
	})
}

func handleSaveLayout(log *slog.Logger, l Layouts) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, ok := layoutOwner(w, r)
		if !ok {
			return
		}
		var body SaveLayoutRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		err := dec.Decode(&body)
		if err == nil {
			if _, next := dec.Token(); !errors.Is(next, io.EOF) {
				err = errors.New("trailing data")
			}
		}
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body must be one JSON object of the fields this request takes")
			return
		}
		err = l.Save.Handle(r.Context(), command.SaveLayoutCommand{
			TenantID: q.TenantID, MembershipID: q.MembershipID, Kind: string(q.Kind),
			Layout: memberlayout.Layout{Lanes: body.Lanes, Hidden: body.Hidden}, Version: body.Version,
		})
		var invalid *memberlayout.ValidationError
		switch {
		case errors.As(err, &invalid):
			httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeInvalidLayout, invalid.Fields)
		case errors.Is(err, memberlayout.ErrVersionConflict):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeVersionConflict, "the layout changed since it was loaded; reload and apply the change again")
		case err != nil:
			internal(w, log, r, "save layout", err)
		default:
			answerLayout(w, log, r, l, q)
		}
	})
}

func handleResetLayout(log *slog.Logger, l Layouts) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, ok := layoutOwner(w, r)
		if !ok {
			return
		}
		err := l.Reset.Handle(r.Context(), command.ResetLayoutCommand{TenantID: q.TenantID, MembershipID: q.MembershipID, Kind: string(q.Kind)})
		switch {
		case errors.Is(err, memberlayout.ErrVersionConflict):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeVersionConflict, "the layout changed while it was reset; try again")
		case err != nil:
			internal(w, log, r, "reset layout", err)
		default:
			answerLayout(w, log, r, l, q)
		}
	})
}
