// wire_companysettings.go — the composition root of the company settings module (ADR 0070).

package main

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/ids"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"

	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"

	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingsapp "github.com/leadkart/leadkart-go/internal/companysettings/app"
	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
)

// wireCompanySettings wires the company_settings module (ADR 0070): the
// versioned commerce policy, its history and the GST rate list. The tenant
// registered seed subscriber and the daily republish job live in cmd/worker.
func wireCompanySettings(deps hostDeps) companysettingsapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
	repo := companysettingsadapters.NewSettingsRepository(pool, tx)
	history := companysettingsadapters.NewSettingsHistoryReader(pool, tx)
	newRateID := func() string { return ids.NewV7().String() }
	bankAccounts := companysettingsadapters.NewBankAccountRepository(pool, tx)
	// Inventory knows which drug schedule classes products carry; this module cannot read
	// its schema, so the composition root binds the port to an Inventory query.
	usage := scheduleUsageBridge{usage: inventoryquery.NewScheduleUsageHandler(inventoryadapters.NewScheduleUsageReader(pool, tx))}

	return companysettingsapp.Application{
		Commands: companysettingsapp.Commands{
			ChangeSettings: companysettingscommand.NewChangeSettingsHandler(repo, usage, now),
			AddGSTRate:     companysettingscommand.NewAddGSTRateHandler(repo, now, newRateID),
			UpdateGSTRate:  companysettingscommand.NewUpdateGSTRateHandler(repo, now),

			AddScheduleClass:        companysettingscommand.NewAddScheduleClassHandler(repo, now, newRateID),
			RenameScheduleClass:     companysettingscommand.NewRenameScheduleClassHandler(repo, now),
			DeactivateScheduleClass: companysettingscommand.NewDeactivateScheduleClassHandler(repo, now),
			ReactivateScheduleClass: companysettingscommand.NewReactivateScheduleClassHandler(repo, now),

			SeedSettings: companysettingscommand.NewSeedSettingsHandler(repo, now),
			Republish:    companysettingscommand.NewRepublishHandler(repo, now),

			CreateBankAccount:    companysettingscommand.NewCreateBankAccountHandler(bankAccounts, now, func() bankaccount.ID { return bankaccount.ID(ids.NewV7().String()) }),
			UpdateBankAccount:    companysettingscommand.NewUpdateBankAccountHandler(bankAccounts, now),
			SetBankAccountActive: companysettingscommand.NewSetBankAccountActiveHandler(bankAccounts, now),
		},
		Queries: companysettingsapp.Queries{
			GetSettings:  companysettingsquery.NewGetSettingsHandler(repo),
			ListHistory:  companysettingsquery.NewListHistoryHandler(history),
			ListGSTRates: companysettingsquery.NewListGSTRatesHandler(repo),

			ListScheduleClasses: companysettingsquery.NewListScheduleClassesHandler(repo),

			ListBankAccounts: companysettingsquery.NewListBankAccountsHandler(bankAccounts),
			GetBankAccount:   companysettingsquery.NewGetBankAccountHandler(bankAccounts),
		},
	}
}

// scheduleUsageBridge binds the company settings port (which drug schedule classes
// do products carry) to the Inventory query.
type scheduleUsageBridge struct {
	usage inventoryquery.ScheduleUsageHandler
}

func (b scheduleUsageBridge) ProductsWithSchedule(ctx context.Context, tenantID tenant.ID) (int64, error) {
	return b.usage.ProductsWithAnyClass(ctx, tenantID)
}
