package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/preference"
)

// GetPreferencesQuery reads the person's saved look. PersonID is the verified token's subject.
type GetPreferencesQuery struct{ PersonID preference.PersonID }

// PreferencesView is the read model of a person's look.
type PreferencesView struct {
	Palette      string
	Mode         string
	Dock         string
	AutoHideDock bool
	Density      string
	Transparency string
	Shortcuts    bool
	// UpdatedAt is when the look was last saved; nil means it was never saved and the
	// values are the server defaults, which the web must tell apart from a saved look.
	UpdatedAt *time.Time
}

// preferencesViewOf maps validated values to the read model.
func preferencesViewOf(v preference.Values) PreferencesView {
	return PreferencesView{
		Palette: string(v.Palette), Mode: string(v.Mode), Dock: string(v.Dock),
		AutoHideDock: v.AutoHideDock, Density: string(v.Density), Transparency: string(v.Transparency), Shortcuts: v.Shortcuts,
	}
}

// GetPreferencesHandler returns the saved look, or the defaults when nothing was saved yet.
type GetPreferencesHandler struct{ repo PreferenceReader }

// NewGetPreferencesHandler wires the handler.
func NewGetPreferencesHandler(repo PreferenceReader) GetPreferencesHandler {
	if repo == nil {
		panic("query: NewGetPreferencesHandler repo required")
	}
	return GetPreferencesHandler{repo: repo}
}

// Handle returns the person's look.
func (h GetPreferencesHandler) Handle(ctx context.Context, q GetPreferencesQuery) (PreferencesView, error) {
	if q.PersonID.IsZero() {
		return PreferencesView{}, errors.New("get_preferences: person id required")
	}
	p, err := h.repo.GetByPersonID(ctx, q.PersonID)
	if errors.Is(err, preference.ErrNotFound) {
		return preferencesViewOf(preference.Defaults()), nil
	}
	if err != nil {
		return PreferencesView{}, fmt.Errorf("get_preferences: %w", err)
	}
	view := preferencesViewOf(p.Values())
	savedAt := p.UpdatedAt()
	view.UpdatedAt = &savedAt
	return view, nil
}
