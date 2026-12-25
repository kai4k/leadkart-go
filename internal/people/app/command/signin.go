package command

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/people/domain/signin"
)

// RecordSignInHandler writes one session's start to the log.
type RecordSignInHandler struct{ repo signin.Repository }

// NewRecordSignInHandler wires the handler.
func NewRecordSignInHandler(repo signin.Repository) RecordSignInHandler {
	if repo == nil {
		panic("command: NewRecordSignInHandler repository required")
	}
	return RecordSignInHandler{repo: repo}
}

// Handle records it; the same session again changes nothing.
func (h RecordSignInHandler) Handle(ctx context.Context, s signin.SignIn) error {
	in, err := signin.NewSignIn(s)
	if err != nil {
		return err
	}
	if err := h.repo.Add(ctx, in); err != nil {
		return fmt.Errorf("record sign-in: %w", err)
	}
	return nil
}
