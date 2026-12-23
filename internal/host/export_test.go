package host

import (
	"context"
	"net/http"
)

// The wiring keeps its methods unexported (a bridge-like exported method is a port, ADR 0085); the
// external host_test package reaches them through these.

func IndexRoutes(x *RouteIndex, mux *http.ServeMux) { x.index(mux) }

func RouteFunc(x *RouteIndex) func(*http.Request) string { return x.route }

func TickJanitor(ctx context.Context, j *ImpersonationJanitor) { j.tick(ctx) }

func ServeJanitor(ctx context.Context, j *ImpersonationJanitor) { j.serve(ctx) }
