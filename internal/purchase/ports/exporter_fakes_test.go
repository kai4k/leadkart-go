package ports_test

import (
	"log/slog"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

// testExporter is the exporter the route tests mount Purchase with.
func testExporter() *tablehttp.Exporter {
	return tablehttp.NewExporter(slog.New(slog.DiscardHandler), tablehttp.DefaultLimits(), authn.ExportCaller, time.Now)
}
