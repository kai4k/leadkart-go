package ports

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// sharedPagePath is where the web app serves a token.
const sharedPagePath = "/d/"

// linkScope is the document whose links a request is about, and who asks.
type linkScope struct {
	tenantID tenant.ID
	entry    kind.Entry
	sourceID string
	scope    leadscope.Scope
	actor    bulkimport.Actor
}

// linkTarget reads the path, holds the kind's read permission and resolves the caller's scope; it
// answers the refusal itself.
func linkTarget(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (linkScope, bool) {
	var none linkScope
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	actor, actorOK := authn.ImportActor(r.Context())
	if !ok || !actorOK {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
		return none, false
	}
	entry, sourceID, ok := documentKind(w, r, a)
	if !ok {
		return none, false
	}
	scope, err := resolveScope(r.Context(), a.LeadTeam, entry)
	if err != nil {
		writeDocumentError(w, r, log, err)
		return none, false
	}
	return linkScope{tenantID: tenant.ID(effTenant), entry: entry, sourceID: sourceID, scope: scope, actor: actor}, true
}

func (s linkScope) query() query.ShareLinksQuery {
	return query.ShareLinksQuery{TenantID: s.tenantID, Kind: s.entry.Slug, SourceID: s.sourceID, Scope: s.scope}
}

// decodeBody reads a JSON body with no unknown field; it answers the refusal itself.
func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON for this route")
		return false
	}
	return true
}

type createShareLinkRequest struct {
	Variant       string `json:"variant"`
	ExpiresInDays *int   `json:"expires_in_days"`
	From          string `json:"from"`
	To            string `json:"to"`
}

// command checks the body against the target's kind; it answers the refusal itself.
func (q createShareLinkRequest) command(w http.ResponseWriter, s linkScope) (command.CreateShareLinkCommand, bool) {
	var none command.CreateShareLinkCommand
	days := sharelink.DefaultTTLDays
	if q.ExpiresInDays != nil {
		days = *q.ExpiresInDays
	}
	if days < 1 || days > sharelink.MaxTTLDays {
		fieldRefused(w, "expires_in_days", "out_of_range")
		return none, false
	}
	variant, ok := variants[q.Variant]
	if !ok {
		fieldRefused(w, "variant", "invalid")
		return none, false
	}
	if q.Variant == "" {
		variant = ""
	}
	var params printdoc.Params
	if s.entry.TakesPeriod {
		params = printdoc.Params{From: q.From, To: q.To}
		if !validPeriod(w, params) {
			return none, false
		}
	}
	return command.CreateShareLinkCommand{
		TenantID: s.tenantID, Kind: s.entry.Slug, SourceID: s.sourceID, Variant: variant, Params: params,
		Scope: s.scope, TTLDays: days, By: renderAuthorOf(s.actor),
	}, true
}

func handleCreateShareLink(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target, ok := linkTarget(w, r, log, a)
		if !ok {
			return
		}
		var body createShareLinkRequest
		if !decodeBody(w, r, &body) {
			return
		}
		cmd, ok := body.command(w, target)
		if !ok {
			return
		}
		res, err := a.Commands.CreateShareLink.Handle(r.Context(), cmd)
		if err != nil {
			writeDocumentError(w, r, log, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedShareLinkDto{
			ID: res.ID.String(), Token: res.Token, Path: sharedPagePath + res.Token, ExpiresAt: res.ExpiresAt,
		})
	})
}

func shareLinkDto(v query.ShareLinkView) ShareLinkDto {
	var revokedAt *time.Time
	if !v.RevokedAt.IsZero() {
		revokedAt = &v.RevokedAt
	}
	return ShareLinkDto{
		ID: v.ID.String(), Variant: string(v.Variant), ExpiresAt: v.ExpiresAt, CreatedAt: v.CreatedAt,
		CreatedByName: v.CreatedByName, RevokedAt: revokedAt, RevokeReason: v.RevokeReason, RevokedByName: v.RevokedByName,
	}
}

func handleListShareLinks(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target, ok := linkTarget(w, r, log, a)
		if !ok {
			return
		}
		res, err := a.Queries.ShareLinks.Handle(r.Context(), target.query())
		if err != nil {
			writeDocumentError(w, r, log, err)
			return
		}
		out := ShareLinkListDto{Items: make([]ShareLinkDto, len(res.Items)), HasMore: res.HasMore}
		for i, v := range res.Items {
			out.Items[i] = shareLinkDto(v)
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

type revokeShareLinkRequest struct {
	Reason string `json:"reason"`
}

func writeShareLinkError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	switch {
	case errors.Is(err, sharelink.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeShareLinkNotFound, "")
	case errors.Is(err, sharelink.ErrAlreadyRevoked):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeAlreadyRevoked, "")
	case errors.Is(err, sharelink.ErrInvalid):
		fieldRefused(w, "reason", "invalid")
	default:
		writeDocumentError(w, r, log, err)
	}
}

func handleRevokeShareLink(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target, ok := linkTarget(w, r, log, a)
		if !ok {
			return
		}
		linkID, ok := httpanswer.PathID(w, r, "linkId")
		if !ok {
			return
		}
		var body revokeShareLinkRequest
		if !decodeBody(w, r, &body) {
			return
		}
		err := a.Commands.RevokeShareLink.Handle(r.Context(), command.RevokeShareLinkCommand{
			TenantID: target.tenantID, Kind: target.entry.Slug, SourceID: target.sourceID, Scope: target.scope,
			LinkID: sharelink.ID(linkID), Reason: body.Reason, By: renderAuthorOf(target.actor),
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[ShareLinkDto]{
			Err:    err,
			MapErr: func(w http.ResponseWriter, err error) { writeShareLinkError(w, r, log, err) },
			Read: func(ctx context.Context) (ShareLinkDto, error) {
				v, err := a.Queries.ShareLinks.One(ctx, target.query(), sharelink.ID(linkID))
				return shareLinkDto(v), err
			},
			WriteJSON: httpanswer.WriteJSON,
			Status:    http.StatusOK,
			Log:       log,
			What:      "revoke share link",
		})
	})
}
