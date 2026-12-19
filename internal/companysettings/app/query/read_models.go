package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/commercesettings"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/documentsettings"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The read models the query handlers load records through (a one-method model is a …Loader). Each
// names only the one read its handler makes, so a handler cannot reach a Repository's writes; the pg
// repositories bind to them at the composition root (TestArch_QueryHandlersReadThroughReadModels).

// SettingsLoader loads a company's stored settings, or the defaults at version 0 when it has none.
type SettingsLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID) (*commercesettings.Settings, error)
}

// BankAccountLoader loads one bank account.
type BankAccountLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id bankaccount.ID) (*bankaccount.Account, error)
}

// DocumentSettingsLoader loads a company's document settings, or the defaults at version 0.
type DocumentSettingsLoader interface {
	GetByID(ctx context.Context, tenantID tenant.ID) (*documentsettings.Settings, error)
}
