//go:build integration

package pgtest_test

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest/pgtestdb"
)

// stampMigration records when it ran, so a clone shows whether its template was rebuilt.
func stampMigration(t testing.TB) string { return fixtureText(t, "stamp_migration") }

func writeMigration(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ownNames returns a name prefix no other test or run uses, and drops what was made under it when t ends.
func ownNames(t *testing.T) string {
	t.Helper()
	ns := "lkt_" + strings.ToLower(rand.Text()[:8]) + "_"
	t.Cleanup(func() {
		if err := pgtest.DropNamespace(ns); err != nil {
			t.Errorf("drop %s*: %v", ns, err)
		}
	})
	return ns
}

// run is one test binary's use of the permanent server: its own [pgtest.Server] under the test's names.
func run(t *testing.T, ns, migrations string) *pgtest.Server {
	t.Helper()
	s := pgtest.NewServerAt("", migrations).Isolate(ns)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return s
}

func TestServer_KeepsTheTemplateUntilAnEarlierMigrationChanges(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	ns, dir := ownNames(t), t.TempDir()
	writeMigration(t, dir, "00001_built.sql", stampMigration(t))
	builtAt := func() string {
		return queryOne(ctx, t, run(t, ns, dir).Database(t).OwnerDSN, (*pgtestdb.Queries).BuiltAt)
	}

	first := builtAt()
	if again := builtAt(); again != first {
		t.Fatalf("unchanged migrations rebuilt the template: %s then %s", first, again)
	}

	writeMigration(t, dir, "00002_more.sql", fixtureText(t, "more_migration"))
	db := run(t, ns, dir).Database(t)
	if got := queryOne(ctx, t, db.OwnerDSN, (*pgtestdb.Queries).BuiltAt); got != first {
		t.Fatalf("an added migration rebuilt the template from scratch: %s then %s", first, got)
	}
	if !queryOne(ctx, t, db.OwnerDSN, (*pgtestdb.Queries).MoreExists) {
		t.Fatal("the added migration was not applied")
	}

	writeMigration(t, dir, "00001_built.sql", stampMigration(t)+"-- changed\n")
	if got := builtAt(); got == first {
		t.Fatal("a changed earlier migration reused the old template")
	}
}

func TestServer_DropsOnlyTheClonesOfRunsThatDied(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	ns, dir := ownNames(t), t.TempDir()
	writeMigration(t, dir, "00001_built.sql", stampMigration(t))

	live, killed := run(t, ns, dir), run(t, ns, dir)
	kept := live.Database(t)
	abandoned, err := killed.Abandon()
	if err != nil {
		t.Fatal(err)
	}

	watcher := run(t, ns, dir).Database(t)
	exists := func(name string) bool {
		return databaseExists(ctx, t, watcher.OwnerDSN, name)
	}
	if exists(abandoned) {
		t.Errorf("the clone %s of a dead run is still there", abandoned)
	}
	if !exists(kept.Name) {
		t.Errorf("the clone %s of a run in progress was dropped", kept.Name)
	}
}

func TestServer_TheAppURLConnectsAsTheAppRole(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	ns, dir := ownNames(t), t.TempDir()
	writeMigration(t, dir, "00001_built.sql", stampMigration(t))
	db := run(t, ns, dir).Database(t)
	if !queryOne(ctx, t, db.AppDSN, (*pgtestdb.Queries).CurrentUserIsAppRole) {
		t.Fatal("the app URL does not connect as leadkart_app")
	}
}

// Packages run side by side on the one server: they must end up sharing one template.
func TestServer_RunsStartingTogetherBuildOneTemplate(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	ns, dir := ownNames(t), t.TempDir()
	writeMigration(t, dir, "00001_built.sql", stampMigration(t))

	stamps := make(chan string, 4)
	t.Run("together", func(t *testing.T) {
		for _, name := range []string{"a", "b", "c", "d"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				stamps <- queryOne(ctx, t, run(t, ns, dir).Database(t).OwnerDSN, (*pgtestdb.Queries).BuiltAt)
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
func TestServer_KeepsABoundedNumberOfTemplates(t *testing.T) {
	t.Parallel()
	ns, dir := ownNames(t), t.TempDir()
	var last *pgtest.Server
	for i := range pgtest.MaxTemplates + 2 {
		writeMigration(t, dir, "00001_built.sql", stampMigration(t)+strings.Repeat("-- branch\n", i))
		last = run(t, ns, dir)
		last.Database(t)
		if i < pgtest.MaxTemplates+1 {
			if err := last.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, err := last.CountTemplates()
	if err != nil {
		t.Fatal(err)
	}
	if got != pgtest.MaxTemplates {
		t.Fatalf("%d templates kept, want %d", got, pgtest.MaxTemplates)
	}
}
