// export_builders.go — the one list of export files, read by the API (which downloads them) and by the
// worker (which writes them).
package host

import (
	"log/slog"
	"time"

	analyticsapp "github.com/leadkart/leadkart-go/internal/analytics/app"
	analyticsports "github.com/leadkart/leadkart-go/internal/analytics/ports"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	dispatchapp "github.com/leadkart/leadkart-go/internal/dispatch/app"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	peopleapp "github.com/leadkart/leadkart-go/internal/people/app"
	peopleports "github.com/leadkart/leadkart-go/internal/people/ports"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
	"github.com/leadkart/leadkart-go/internal/purchase/ports/exportfiles"
)

// ExportSources are the applications the export files are read from.
type ExportSources struct {
	ITC04     purchasequery.Itc04Handler
	Orders    ordersapp.Application
	Crm       crmapp.Application
	CrmNames  crmquery.MemberNameReader
	Inventory inventoryapp.Application
	Purchase  purchaseapp.Application
	Dispatch  dispatchapp.Application
	Analytics analyticsapp.Application
	People    peopleapp.Application
}

// ExportBuilders are the builders of every file a member can ask for.
func ExportBuilders(log *slog.Logger, now func() time.Time, s ExportSources) []tablehttp.Builder {
	exporter := func() *tablehttp.Exporter { return tablehttp.NewExporter(log, now) }
	files := append([]tablehttp.Builder{exportfiles.ITC04(s.ITC04)}, ordersports.ExportBuilders(exporter(), s.Orders, log)...)
	files = append(files, ordersports.ReturnBuilders(exporter(), s.Orders)...)
	files = append(files, crmports.ExportBuilders(exporter(), s.Crm, s.CrmNames, log)...)
	files = append(files, inventoryports.ExportBuilders(exporter(), s.Inventory, log)...)
	files = append(files, purchaseports.ExportBuilders(exporter(), s.Purchase, log)...)
	files = append(files, dispatchports.ExportBuilders(exporter(), s.Dispatch, log)...)
	files = append(files, analyticsports.ExportBuilders(exporter(), s.Analytics, log)...)
	return append(files, peopleports.ExportBuilders(exporter(), s.People, log)...)
}
