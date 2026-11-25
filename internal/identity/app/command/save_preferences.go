package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/preference"
)

// SavePreferencesCommand replaces the person's whole look. PersonID is the verified token's
// subject, never a body value: a person can only ever save their own.
type SavePreferencesCommand struct {
	PersonID preference.PersonID
	Raw      preference.Raw
}

// SavePreferencesHandler saves a person's look and returns what is now stored.
type SavePreferencesHandler struct {
	repo preference.Repository
	now  func() time.Time
}

// NewSavePreferencesHandler wires the handler. A nil now is time.Now.
func NewSavePreferencesHandler(repo preference.Repository, now func() time.Time) SavePreferencesHandler {
	if repo == nil {
		panic("command: NewSavePreferencesHandler repo required")
	}
	if now == nil {
		now = time.Now
	}
	return SavePreferencesHandler{repo: repo, now: now}
}

// Handle validates the look (a [*preference.ValidationError] names every refused field and
// nothing is written), then updates the person's row, or adds it on the first save. Two first
// saves racing: the one that loses Add updates the winner's row.
func (h SavePreferencesHandler) Handle(ctx context.Context, cmd SavePreferencesCommand) (preference.Values, error) {
	if cmd.PersonID.IsZero() {
		return preference.Values{}, errors.New("save_preferences: person id required")
	}
	values, err := preference.NewValues(cmd.Raw)
	if err != nil {
		return preference.Values{}, err
	}
	now := h.now()
	update := func() error {
		return h.repo.UpdateByID(ctx, cmd.PersonID, func(p *preference.Preferences) (bool, error) {
			p.Replace(values, now)
			return true, nil
		})
	}
	err = update()
	if errors.Is(err, preference.ErrNotFound) {
		p, nerr := preference.New(cmd.PersonID, values, now)
		if nerr != nil {
			return preference.Values{}, fmt.Errorf("save_preferences: %w", nerr)
		}
		err = h.repo.Add(ctx, p)
		if errors.Is(err, preference.ErrAlreadyExists) {
			err = update()
		}
	}
	if err != nil {
		return preference.Values{}, fmt.Errorf("save_preferences: %w", err)
	}
	return values, nil
}
