package ports

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/preference"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

func preferencesToDto(v query.PreferencesView) PreferencesDto {
	return PreferencesDto{
		Palette: v.Palette, Mode: v.Mode, Dock: v.Dock, AutoHideDock: v.AutoHideDock,
		Density: v.Density, Transparency: v.Transparency,
	}
}

// handleGetPreferences serves GET /api/v1/auth/me/preferences: the signed-in person's saved
// look, or the defaults when nothing was saved. The person is the token's subject, never a
// path or query value, so there is no way to read another person's look.
func handleGetPreferences(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			// RequireFreshStamp short-circuits before this; reaching here is a wiring bug.
			log.ErrorContext(r.Context(), "preferences: missing claims in authenticated handler")
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		v, err := a.Queries.GetPreferences.Handle(r.Context(), query.GetPreferencesQuery{PersonID: preference.PersonID(c.Subject)})
		if err != nil {
			log.ErrorContext(r.Context(), "get preferences failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		writeJSON(w, http.StatusOK, preferencesToDto(v))
	})
}

// handlePutPreferences serves PUT /api/v1/auth/me/preferences: replaces the whole look and
// answers the stored resource (ADR 0038). An unlisted value is 422 validation_failed with the
// refused fields named; a missing or mistyped key is the full-replace 400 invalid_body.
func handlePutPreferences(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			// RequireFreshStamp short-circuits before this; reaching here is a wiring bug.
			log.ErrorContext(r.Context(), "preferences: missing claims in authenticated handler")
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		var req PreferencesDto
		if !decodeFullBody(w, r, &req) {
			return
		}
		v, err := a.Commands.SavePreferences.Handle(r.Context(), command.SavePreferencesCommand{
			PersonID: preference.PersonID(c.Subject),
			Raw: preference.Raw{
				Palette: req.Palette, Mode: req.Mode, Dock: req.Dock, AutoHideDock: &req.AutoHideDock,
				Density: req.Density, Transparency: req.Transparency,
			},
		})
		var ve *preference.ValidationError
		switch {
		case errors.As(err, &ve):
			writeValidationError(w, "One or more fields are invalid", ve.Fields)
		case err != nil:
			log.ErrorContext(r.Context(), "save preferences failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
		default:
			writeJSON(w, http.StatusOK, preferencesToDto(query.PreferencesViewOf(v)))
		}
	})
}
