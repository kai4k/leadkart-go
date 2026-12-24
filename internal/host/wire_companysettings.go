// wire_companysettings.go — the composition root of the company settings module (ADR 0070).

package host

import (
	"github.com/leadkart/leadkart-go/internal/host/bridges"

	companysettingsapp "github.com/leadkart/leadkart-go/internal/companysettings/app"
	companysettingsservice "github.com/leadkart/leadkart-go/internal/companysettings/service"
	documentsadapters "github.com/leadkart/leadkart-go/internal/documents/adapters"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
)

// WireCompanySettings binds the company_settings module's neighbours (ADR 0070). The tenant
// registered seed subscriber and the daily republish job live in cmd/worker.
func WireCompanySettings(deps Deps) companysettingsapp.Application {
	tx := deps.Tx
	return companysettingsservice.NewApplication(deps.Pool, tx, companysettingsservice.Neighbours{
		ScheduleUsage: bridges.NewScheduleUsage(tx),
		NumberSeries:  bridges.NewNumberSeries(tx, deps.Now),
		Files:         bridges.FileInfo{Files: documentsquery.NewFileInfoHandler(documentsadapters.NewFileRepository(tx))},
	}, deps.Now)
}
