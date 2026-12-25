package pgtest

import "go.uber.org/goleak"

// GoleakOptions returns the canonical goroutine-leak ignore list for the
// integration TestMains that wrap m.Run() with goleak.Find after RunMain.
// It covers library-managed background goroutines that legitimately
// outlive the test process and are not leaks. Pass extra options to
// append package-specific ignores.
//
// Ignored:
//   - pgxpool background health-check goroutine
func GoleakOptions(extra ...goleak.Option) []goleak.Option {
	opts := []goleak.Option{
		goleak.IgnoreTopFunction("github.com/jackc/pgx/v5/pgxpool.(*Pool).backgroundHealthCheck"),
	}
	return append(opts, extra...)
}
