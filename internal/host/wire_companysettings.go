// wire_companysettings.go — the composition root of the company settings module (ADR 0070).

package host

import (
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/host/bridges"

	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingsapp "github.com/leadkart/leadkart-go/internal/companysettings/app"
	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
	documentsadapters "github.com/leadkart/leadkart-go/internal/documents/adapters"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
)

// wireCompanySettings wires the company_settings module (ADR 0070): the
// versioned commerce policy, its history and the GST rate list. The tenant
// registered seed subscriber and the daily republish job live in cmd/worker.
func WireCompanySettings(deps HostDeps) companysettingsapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
	repo := companysettingsadapters.NewSettingsRepository(pool, tx)
	history := companysettingsadapters.NewSettingsHistoryReader(pool, tx)
	newRateID := func() string { return ids.NewV7().String() }
	bankAccounts := companysettingsadapters.NewBankAccountRepository(pool, tx)
	documentSettings := companysettingsadapters.NewDocumentSettingsRepository(pool, tx)
	// Inventory knows which drug schedule classes products carry; this module cannot read
	// its schema, so the composition root binds the port to an Inventory query.
	usage := bridges.NewScheduleUsage(tx)
	// Orders knows what the invoice and credit-note series printed; a document prefix change is judged
	// against it through the same kind of bridge.
	series := bridges.NewNumberSeries(tx, now)

	return companysettingsapp.Application{
		Commands: companysettingsapp.Commands{
			ChangeSettings: companysettingscommand.NewChangeSettingsHandler(repo, usage, series, now),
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

			SaveDocumentSettings: companysettingscommand.NewSaveDocumentSettingsHandler(documentSettings, bankAccounts, bridges.FileInfo{Files: documentsquery.NewFileInfoHandler(documentsadapters.NewFileRepository(tx))}, now),
		},
		Queries: companysettingsapp.Queries{
			GetSettings:  companysettingsquery.NewGetSettingsHandler(repo),
			ListHistory:  companysettingsquery.NewListHistoryHandler(history),
			ListGSTRates: companysettingsquery.NewListGSTRatesHandler(repo),

			ListScheduleClasses: companysettingsquery.NewListScheduleClassesHandler(repo),

			ListBankAccounts: companysettingsquery.NewListBankAccountsHandler(bankAccounts),
			GetBankAccount:   companysettingsquery.NewGetBankAccountHandler(bankAccounts),

			GetDocumentSettings: companysettingsquery.NewGetDocumentSettingsHandler(documentSettings, bankAccounts),
			PrintSettings:       companysettingsquery.NewPrintSettingsHandler(documentSettings, bankAccounts),
			PrintBankAccount:    companysettingsquery.NewPrintBankAccountHandler(bankAccounts),
			CopyLabels:          companysettingsquery.NewCopyLabelsHandler(documentSettings),
		},
	}
}
