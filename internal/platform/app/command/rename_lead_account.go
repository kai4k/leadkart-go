package command

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// RenameLeadAccountCommand carries a company's new display name (identity.tenant_profile_updated.v1). The slug
// never changes.
type RenameLeadAccountCommand struct {
	TenantID leadaccount.TenantID
	NewName  string
}

// RenameLeadAccountHandler keeps the account's company name current. Replays are no-ops: renaming to the name it
// holds writes the same row. A missing account is an error, so the delivery is retried until the registration's
// own handler has created it.
type RenameLeadAccountHandler struct {
	accounts leadaccount.Repository
}

// NewRenameLeadAccountHandler wires the handler.
func NewRenameLeadAccountHandler(accounts leadaccount.Repository) RenameLeadAccountHandler {
	return RenameLeadAccountHandler{accounts: accounts}
}

// Handle renames the account.
func (h RenameLeadAccountHandler) Handle(ctx context.Context, cmd RenameLeadAccountCommand) error {
	err := h.accounts.UpdateByID(ctx, cmd.TenantID, func(a *leadaccount.LeadAccount) (bool, error) {
		before := a.CompanyName()
		a.Rename(cmd.NewName)
		return a.CompanyName() != before, nil
	})
	if err != nil {
		return fmt.Errorf("rename lead account: %w", err)
	}
	return nil
}
