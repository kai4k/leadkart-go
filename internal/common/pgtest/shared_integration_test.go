//go:build integration

// arch-test:raw-sql-justified — harness proofs: they read the catalog of the test server itself.
package pgtest_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// stampMigration records when it ran, so a clone shows whether its template was rebuilt.
const stampMigration = `-- +goose Up
CREATE TABLE public.built (at timestamptz NOT NULL);
INSERT INTO public.built VALUES (clock_timestamp());
`

func writeMigration(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// permanentServer boots a throwaway server and returns the URL that stands for a permanent one.
func permanentServer(t *testing.T) string {
	t.Helper()
	host := pgtest.NewThrowawayServer()
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	url, err := host.URL()
	if err != nil {
		t.Fatal(err)
	}
	return url
}

// run is one test binary's use of the permanent server: its own [pgtest.Server] on the same URL.
func run(t *testing.T, url, migrations string) *pgtest.Server {
	t.Helper()
	s := pgtest.NewServerAt(url, migrations)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return s
}

// arch-test:parallel-safe — own throwaway server.
func TestServer_KeepsTheTemplateUntilAnEarlierMigrationChanges(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	url, dir := permanentServer(t), t.TempDir()
	writeMigration(t, dir, "00001_built.sql", stampMigration)
	builtAt := func() string {
		return queryOne[string](ctx, t, run(t, url, dir).Database(t).OwnerDSN, `SELECT at::text FROM public.built`)
	}

	first := builtAt()
	if again := builtAt(); again != first {
		t.Fatalf("unchanged migrations rebuilt the template: %s then %s", first, again)
	}

	writeMigration(t, dir, "00002_more.sql", "-- +goose Up\nCREATE TABLE public.more (id int);\n")
	db := run(t, url, dir).Database(t)
	if got := queryOne[string](ctx, t, db.OwnerDSN, `SELECT at::text FROM public.built`); got != first {
		t.Fatalf("an added migration rebuilt the template from scratch: %s then %s", first, got)
	}
	if !queryOne[bool](ctx, t, db.OwnerDSN, `SELECT to_regclass('public.more') IS NOT NULL`) {
		t.Fatal("the added migration was not applied")
	}

	writeMigration(t, dir, "00001_built.sql", stampMigration+"-- changed\n")
	if got := builtAt(); got == first {
		t.Fatal("a changed earlier migration reused the old template")
	}
}

// arch-test:parallel-safe — own throwaway server.
func TestServer_DropsOnlyTheClonesOfRunsThatDied(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	url, dir := permanentServer(t), t.TempDir()
	writeMigration(t, dir, "00001_built.sql", stampMigration)

	live, killed := run(t, url, dir), run(t, url, dir)
	kept := live.Database(t)
	abandoned, err := killed.Abandon()
	if err != nil {
		t.Fatal(err)
	}

	watcher := run(t, url, dir).Database(t)
	exists := func(name string) bool {
		return queryOne[bool](ctx, t, watcher.OwnerDSN, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name)
	}
	if exists(abandoned) {
		t.Errorf("the clone %s of a dead run is still there", abandoned)
	}
	if !exists(kept.Name) {
		t.Errorf("the clone %s of a run in progress was dropped", kept.Name)
	}
}

// arch-test:parallel-safe — own throwaway server.
func TestServer_APermanentServerRefusesEmptyDatabases(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	url, dir := permanentServer(t), t.TempDir()
	writeMigration(t, dir, "00001_built.sql", stampMigration)
	db := run(t, url, dir).Database(t)
	if !queryOne[bool](ctx, t, db.AppDSN, `SELECT current_user = 'leadkart_app'`) {
		t.Fatal("the app URL does not connect as leadkart_app")
	}
	if err := run(t, url, dir).StartEmpty(); err == nil {
		t.Fatal("a permanent server handed out an empty database for role-changing tests")
	}
}

// Packages run side by side on the one server: they must end up sharing one template.
//
// arch-test:parallel-safe — own throwaway server.
func TestServer_RunsStartingTogetherBuildOneTemplate(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	url, dir := permanentServer(t), t.TempDir()
	writeMigration(t, dir, "00001_built.sql", stampMigration)

	stamps := make(chan string, 4)
	t.Run("together", func(t *testing.T) {
		for _, name := range []string{"a", "b", "c", "d"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				stamps <- queryOne[string](ctx, t, run(t, url, dir).Database(t).OwnerDSN, `SELECT at::text FROM public.built`)
			})
		}
	})
	close(stamps)
	first := <-stamps
	for stamp := range stamps {
		if stamp != first {
			t.Errorf("two templates were built: %s and %s", first, stamp)
		}
	}
}

// Every branch with its own migrations adds a template; the server keeps only the latest used.
//
// arch-test:parallel-safe — own throwaway server.
func TestServer_KeepsABoundedNumberOfTemplates(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	url, dir := permanentServer(t), t.TempDir()
	var last pgtest.Database
	for i := range pgtest.MaxTemplates + 2 {
		writeMigration(t, dir, "00001_built.sql", stampMigration+strings.Repeat("-- branch\n", i))
		s := pgtest.NewServerAt(url, dir)
		last = s.Database(t)
		if i < pgtest.MaxTemplates+1 {
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			continue
		}
		t.Cleanup(func() { _ = s.Close() })
	}
	got := queryOne[int](ctx, t, last.OwnerDSN, `SELECT count(*) FROM pg_database WHERE datname LIKE 'lk\_tmpl\_%'`)
	if got != pgtest.MaxTemplates {
		t.Fatalf("%d templates kept, want %d", got, pgtest.MaxTemplates)
	}
}
