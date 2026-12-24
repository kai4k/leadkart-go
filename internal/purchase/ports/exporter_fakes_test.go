package ports_test

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

// testExporter is the exporter the route tests mount Purchase with.
func testExporter() *tablehttp.Exporter {
	return tablehttp.NewExporter(slog.New(slog.DiscardHandler), time.Now)
}

// noAsks is the requester of a route test that asks for no export.
type noAsks struct{}

func (noAsks) Request(context.Context, string, string, tablehttp.Format, url.Values) (string, error) {
	return "", errors.New("unexpected export ask")
}
