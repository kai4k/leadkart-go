package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/preference"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

func preferencesToDto(v query.PreferencesView) PreferencesDto {
	return PreferencesDto{
		PreferencesRequest: PreferencesRequest{
			Palette: v.Palette, Mode: v.Mode, Dock: v.Dock, AutoHideDock: v.AutoHideDock,
			Density: v.Density, Transparency: v.Transparency, Shortcuts: v.Shortcuts,
		},
		UpdatedAt: v.UpdatedAt,
	}
}

// readPreferencesDto is the one read of the signed-in person's look, shared by GET and the PUT
// answer (ADR 0074). The person is the token's subject, never a path or query value, so there
// is no way to read another person's look.
func readPreferencesDto(ctx context.Context, a app.Application, personID preference.PersonID) (PreferencesDto, error) {
	v, err := a.Queries.GetPreferences.Handle(ctx, query.GetPreferencesQuery{PersonID: personID})
	if err != nil {
		return PreferencesDto{}, err
	}
	return preferencesToDto(v), nil
}

// handleGetPreferences serves GET /api/v1/auth/me/preferences: always 200 with the signed-in
// person's saved look, or the defaults with updated_at null when nothing was saved yet.
func handleGetPreferences(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			// RequireFreshStamp short-circuits before this; reaching here is a wiring bug.
			log.ErrorContext(r.Context(), "preferences: missing claims in authenticated handler")
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		dto, err := readPreferencesDto(r.Context(), a, preference.PersonID(c.Subject))
		if err != nil {
			log.ErrorContext(r.Context(), "get preferences failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

// handlePutPreferences serves PUT /api/v1/auth/me/preferences: replaces the whole look and
// answers the stored resource as GET returns it (ADR 0074). An unlisted value is 422
// validation_failed with the refused fields named; a missing or mistyped key is the
// full-replace 400 invalid_body.
func handlePutPreferences(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			// RequireFreshStamp short-circuits before this; reaching here is a wiring bug.
			log.ErrorContext(r.Context(), "preferences: missing claims in authenticated handler")
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		var req PreferencesRequest
		if !decodeFullBody(w, r, &req) {
			return
		}
		personID := preference.PersonID(c.Subject)
		err := a.Commands.SavePreferences.Handle(r.Context(), command.SavePreferencesCommand{
			PersonID: personID,
			Raw: preference.Raw{
				Palette: req.Palette, Mode: req.Mode, Dock: req.Dock, AutoHideDock: &req.AutoHideDock,
				Density: req.Density, Transparency: req.Transparency, Shortcuts: &req.Shortcuts,
			},
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[PreferencesDto]{
			Log: log, What: "read preferences after save", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) {
				var ve *preference.ValidationError
				if errors.As(err, &ve) {
					writeValidationError(w, "One or more fields are invalid", ve.Fields)
					return
				}
				log.ErrorContext(r.Context(), "save preferences failed", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			},
			// the person's own look: no permission gates the GET beyond signing in
			Read: func(ctx context.Context) (PreferencesDto, error) {
				return readPreferencesDto(ctx, a, personID)
			},
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}
