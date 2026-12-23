//go:build integration

package hosttest

import (
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	crmreminder "github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
)

const LeadsBulkURL = "/api/v1/crm/leads/bulk"

// newImportedLeadSteps is the worker's subscriber of the imported leads' next steps, on pool.
func newImportedLeadSteps(pool *pgxpool.Pool) *crmsubscribers.ImportedLeadStepsSubscriber {
	tx := pg.NewTransactor(pool)
	leads := crmadapters.NewCrmLeadRepository(pool, tx)
	create := crmcommand.NewCreateReminderHandler(leads, crmadapters.NewReminderRepository(pool, tx), tx, time.Now,
		func() crmreminder.ID { return crmreminder.ID(ids.NewV7().String()) })
	return crmsubscribers.NewImportedLeadStepsSubscriber(crmcommand.NewApplyImportedLeadStepsHandler(leads,
		crmadapters.NewLeadNoteRepository(pool, tx), create, time.Now, func() leadnote.ID { return leadnote.ID(ids.NewV7().String()) }))
}

// importLeads sends rows as a dry run and then the commit of that import, as the owner.
func (r *ConformanceRig) ImportLeads(t *testing.T, rows ...crmcommand.ImportLeadRow) (dry, committed []bulkimport.Landed) {
	t.Helper()
	res := r.F.DoWithHeaders(t, http.MethodPost, LeadsBulkURL, r.Owner.AccessToken,
		bulkimport.LandingRequest[crmcommand.ImportLeadRow]{DryRun: true, FileName: "leads.xlsx", LastChunk: true, Rows: rows},
		map[string]string{"X-Forwarded-For": "198.51.100.51"})
	r.F.WantStatus(t, "the leads dry run", res, http.StatusOK)
	answer := DecodeInto[LandedAnswer](t, res.Body)
	committed = r.Post(t, LeadsBulkURL, bulkimport.LandingRequest[crmcommand.ImportLeadRow]{ImportID: answer.ImportID, FileName: "leads.xlsx", LastChunk: true, Rows: rows})
	return answer.Results, committed
}
