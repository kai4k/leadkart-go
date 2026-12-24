// Package service wires the company_settings module (ADR 0070) for the hosts and its component test.
package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	"github.com/leadkart/leadkart-go/internal/companysettings/app"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	"github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/bankaccount"
)

// Neighbours are what this module asks other modules. The host binds them to query bridges, tests to fakes.
type Neighbours struct {
	// ScheduleUsage is Inventory's: how many products carry a drug schedule class.
	ScheduleUsage command.ScheduleUsageReader
	// NumberSeries is Orders': what the invoice and credit-note series printed.
	NumberSeries command.NumberSeriesReader
	// Files is Documents': the purpose of an uploaded file.
	Files command.FileInfoReader
}

// NewApplication builds the module's commands and queries.
func NewApplication(pool *pgxpool.Pool, tx *pg.Transactor, n Neighbours, now func() time.Time) app.Application {
	repo := adapters.NewSettingsRepository(pool, tx)
	history := adapters.NewSettingsHistoryReader(pool, tx)
	newRateID := func() string { return ids.NewV7().String() }
	bankAccounts := adapters.NewBankAccountRepository(pool, tx)
	documentSettings := adapters.NewDocumentSettingsRepository(pool, tx)

	return app.Application{
		Commands: app.Commands{
			ChangeSettings: command.NewChangeSettingsHandler(repo, n.ScheduleUsage, n.NumberSeries, now),
			AddGSTRate:     command.NewAddGSTRateHandler(repo, now, newRateID),
			UpdateGSTRate:  command.NewUpdateGSTRateHandler(repo, now),

			AddScheduleClass:        command.NewAddScheduleClassHandler(repo, now, newRateID),
			RenameScheduleClass:     command.NewRenameScheduleClassHandler(repo, now),
			DeactivateScheduleClass: command.NewDeactivateScheduleClassHandler(repo, now),
			ReactivateScheduleClass: command.NewReactivateScheduleClassHandler(repo, now),

			SeedSettings: command.NewSeedSettingsHandler(repo, now),
			Republish:    command.NewRepublishHandler(repo, now),

			CreateBankAccount:    command.NewCreateBankAccountHandler(bankAccounts, now, func() bankaccount.ID { return bankaccount.ID(ids.NewV7().String()) }),
			UpdateBankAccount:    command.NewUpdateBankAccountHandler(bankAccounts, now),
			SetBankAccountActive: command.NewSetBankAccountActiveHandler(bankAccounts, now),

			SaveDocumentSettings: command.NewSaveDocumentSettingsHandler(documentSettings, bankAccounts, n.Files, now),
		},
		Queries: app.Queries{
			GetSettings:  query.NewGetSettingsHandler(repo),
			ListHistory:  query.NewListHistoryHandler(history),
			ListGSTRates: query.NewListGSTRatesHandler(repo),

			ListScheduleClasses: query.NewListScheduleClassesHandler(repo),

			ListBankAccounts: query.NewListBankAccountsHandler(bankAccounts),
			GetBankAccount:   query.NewGetBankAccountHandler(bankAccounts),

			GetDocumentSettings: query.NewGetDocumentSettingsHandler(documentSettings, bankAccounts),
			PrintSettings:       query.NewPrintSettingsHandler(documentSettings, bankAccounts),
			PrintBankAccount:    query.NewPrintBankAccountHandler(bankAccounts),
			CopyLabels:          query.NewCopyLabelsHandler(documentSettings),
		},
	}
}
