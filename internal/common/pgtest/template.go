//go:build integration

// arch-test:raw-sql-reason — builds, promotes, renames and drops template databases, and takes the build locks. Postgres
//   administration for the harness.

// template.go: the migrated database every test database is copied from. It is named by the content of
// the migration files, so a permanent server migrates only when they change: not at all for the same
// files, only the new ones when files were added after an existing template's, from nothing otherwise.
package pgtest

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	templatePrefix = "lk_tmpl_"
	buildPrefix    = "lk_build_"
	// maxTemplates bounds the templates kept, for clones of the repository on different branches.
	maxTemplates = 5
	// lockBuild serialises template work across runs; lockTemplate is held shared by the runs that
	// copy a template, so it is not dropped under them.
	lockBuild    = 7038
	lockTemplate = 7039
)

// manifest is what a template was built from, kept as the database's comment.
type manifest struct {
	Used  time.Time   `json:"used"`
	Files [][2]string `json:"files"` // name and content hash, in goose's order
}

type template struct {
	name string
	manifest
}

// ensureTemplate returns the template for the migration files, once per server.
func (s *Server) ensureTemplate(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.template != "" {
		return s.template, nil
	}
	dir := s.migrations
	if dir == "" {
		found, err := findMigrationsDir()
		if err != nil {
			return "", fmt.Errorf("find migrations: %w", err)
		}
		dir = found
	}
	files, hash, err := hashMigrations(dir)
	if err != nil {
		return "", err
	}
	name := templatePrefix + hash

	if _, err := s.conn.Exec(ctx, "SELECT pg_advisory_lock($1, 0)", lockBuild); err != nil {
		return "", fmt.Errorf("build lock: %w", err)
	}
	err = s.prepareTemplate(ctx, name, dir, files)
	_, unlockErr := s.conn.Exec(ctx, "SELECT pg_advisory_unlock($1, 0)", lockBuild)
	if err := errors.Join(err, unlockErr); err != nil {
		return "", err
	}
	s.template = name
	return name, nil
}

// prepareTemplate runs under the build lock.
func (s *Server) prepareTemplate(ctx context.Context, name, dir string, files [][2]string) error {
	if s.permanent {
		// autovacuum is off and every clone writes these shared catalogs.
		if _, err := s.conn.Exec(ctx, "VACUUM pg_catalog.pg_database, pg_catalog.pg_shdepend, pg_catalog.pg_shdescription"); err != nil {
			return fmt.Errorf("vacuum shared catalogs: %w", err)
		}
		if err := s.sweepClones(ctx, s.conn); err != nil {
			return err
		}
	}
	templates, err := listTemplates(ctx, s.conn)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(templates, func(t template) bool { return t.name == name }) {
		if err := s.build(ctx, name, dir, newestPrefix(templates, files)); err != nil {
			return err
		}
	}
	if err := describe(ctx, s.conn, name, manifest{Used: time.Now().UTC(), Files: files}); err != nil {
		return err
	}
	if _, err := s.conn.Exec(ctx, "SELECT pg_advisory_lock_shared($1, hashtext($2))", lockTemplate, name); err != nil {
		return fmt.Errorf("template lock: %w", err)
	}
	return prune(ctx, s.conn, name)
}

// build migrates a database under another name, so a killed run leaves nothing that looks finished.
func (s *Server) build(ctx context.Context, name, dir, base string) error {
	leftovers, err := databaseNames(ctx, s.conn, buildPrefix)
	if err != nil {
		return err
	}
	for _, leftover := range leftovers { // only the lock holder builds: these are dead
		if err := dropDatabase(ctx, s.conn, leftover); err != nil {
			return err
		}
	}
	building := buildPrefix + strings.TrimPrefix(name, templatePrefix)
	create := "CREATE DATABASE " + building
	if base != "" {
		create += " TEMPLATE " + base
	}
	if _, err := s.conn.Exec(ctx, create); err != nil {
		return fmt.Errorf("%s: %w", create, err)
	}
	dsn, err := s.dsn(nil, building)
	if err != nil {
		return err
	}
	if err := applyMigrations(ctx, dsn, dir); err != nil {
		return err
	}
	// A database cannot be copied while something is connected to it, so nothing may connect again.
	for _, stmt := range []string{
		"ALTER DATABASE " + building + " WITH IS_TEMPLATE true ALLOW_CONNECTIONS false",
		"ALTER DATABASE " + building + " RENAME TO " + name,
	} {
		if _, err := s.conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("%s: %w", stmt, err)
		}
	}
	return nil
}

// newestPrefix is the template that holds the most of files' beginning and nothing else: the one the
// added migrations can be applied on top of. Goose refuses a new file numbered below an applied one, so
// anything but a prefix is built from nothing.
func newestPrefix(templates []template, files [][2]string) string {
	best, length := "", 0
	for _, t := range templates {
		n := len(t.Files)
		if n > length && n < len(files) && slices.Equal(t.Files, files[:n]) {
			best, length = t.name, n
		}
	}
	return best
}

// prune drops the least recently used templates beyond maxTemplates that no run is copying.
func prune(ctx context.Context, conn *pgx.Conn, keep string) error {
	templates, err := listTemplates(ctx, conn)
	if err != nil {
		return err
	}
	slices.SortFunc(templates, func(a, b template) int {
		return cmp.Or(b.Used.Compare(a.Used), cmp.Compare(a.name, b.name))
	})
	for _, t := range templates[min(maxTemplates, len(templates)):] {
		if t.name == keep {
			continue
		}
		err := ifFree(ctx, conn, lockTemplate, t.name, func() error {
			if _, err := conn.Exec(ctx, "ALTER DATABASE "+t.name+" WITH IS_TEMPLATE false"); err != nil {
				return fmt.Errorf("retire %s: %w", t.name, err)
			}
			return dropDatabase(ctx, conn, t.name)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func listTemplates(ctx context.Context, conn *pgx.Conn) ([]template, error) {
	rows, err := conn.Query(ctx, `SELECT datname, COALESCE(shobj_description(oid, 'pg_database'), '')
		FROM pg_database WHERE starts_with(datname, $1)`, templatePrefix)
	if err != nil {
		return nil, fmt.Errorf("list templates: %w", err)
	}
	var name, comment string
	var templates []template
	_, err = pgx.ForEachRow(rows, []any{&name, &comment}, func() error {
		t := template{name: name}
		// One without a manifest is still usable by name, but nothing can be built on it.
		_ = json.Unmarshal([]byte(comment), &t.manifest)
		templates = append(templates, t)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list templates: %w", err)
	}
	return templates, nil
}

func describe(ctx context.Context, conn *pgx.Conn, name string, m manifest) error {
	comment, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	// COMMENT takes no parameters.
	literal := "'" + strings.ReplaceAll(string(comment), "'", "''") + "'"
	if _, err := conn.Exec(ctx, "COMMENT ON DATABASE "+name+" IS "+literal); err != nil {
		return fmt.Errorf("describe %s: %w", name, err)
	}
	return nil
}

// hashMigrations returns each file's hash and one over all of them. Line endings are ignored: two
// checkouts of the same commit may differ in them.
func hashMigrations(dir string) (files [][2]string, all string, err error) {
	root := os.DirFS(dir)
	entries, err := fs.ReadDir(root, ".") // sorted by name, goose's version order
	if err != nil {
		return nil, "", fmt.Errorf("migrations: %w", err)
	}
	sum := sha256.New()
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".sql" {
			continue
		}
		body, err := fs.ReadFile(root, entry.Name())
		if err != nil {
			return nil, "", fmt.Errorf("migrations: %w", err)
		}
		one := sha256.Sum256([]byte(strings.ReplaceAll(string(body), "\r\n", "\n")))
		file := [2]string{entry.Name(), hex.EncodeToString(one[:8])}
		files = append(files, file)
		sum.Write([]byte(file[0] + ":" + file[1] + "\n"))
	}
	return files, hex.EncodeToString(sum.Sum(nil)[:8]), nil
}
