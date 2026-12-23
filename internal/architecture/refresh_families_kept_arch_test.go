// refresh_families_kept_arch_test.go - ADR 0079: a company-choice token is used once because it
// carries the number of refresh families the person ever opened. That number only grows while no
// family row is ever deleted; a retention purge of revoked families would let an old token be
// current again (A-B-A). Review T7 M3.

package architecture_test

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// familyDelete finds SQL that removes refresh-family rows: a DELETE from the table (ONLY included,
// review M2) or a TRUNCATE naming it.
var familyDelete = regexp.MustCompile(`(?is)\bDELETE\s+FROM\s+(?:ONLY\s+)?(?:"?identity"?\.)?"?refresh_token_families"?\b|\bTRUNCATE\b[^;]*\brefresh_token_families\b`)

// TestArch_RefreshFamilies_AreNeverDeleted asserts that no shipped SQL (sqlc queries, migrations
// going up, a query string in Go, or an operations script or container file under scripts/ and
// docker/, review M2) deletes or truncates identity.refresh_token_families, and that
// the family repository has no delete method. The company-choice token's single use rests on it
// (`refreshtoken.Repository.CountForPerson`). A migration's down section may drop the table.
//
// arch-test:no-negative-fixture — assertion target is the shipping SQL and Go sources; the
// pattern's own positive cases are checked in-line below.
func TestArch_RefreshFamilies_AreNeverDeleted(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"DELETE FROM identity.refresh_token_families WHERE revoked_at < $1",
		"delete from refresh_token_families",
		"TRUNCATE identity.refresh_tokens, identity.refresh_token_families",
		"DELETE FROM ONLY identity.refresh_token_families WHERE revoked_at < now()", // review M2
	} {
		if !familyDelete.MatchString(s) {
			t.Fatalf("the pattern misses %q", s)
		}
	}
	root := repoRootDir(t)
	examined := 0
	for _, dir := range []string{"internal", "cmd", "migrations", "scripts", "docker"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if strings.HasSuffix(p, "_test.go") || !scannedForFamilyDeletes(p) {
				return nil
			}
			examined++
			src := mustReadFile(t, p)
			if strings.HasSuffix(p, ".sql") {
				src, _, _ = strings.Cut(src, "-- +goose Down") // a down migration may drop the table
			}
			if m := familyDelete.FindString(src); m != "" {
				t.Errorf("%s deletes refresh families (%q): they are revoked, never deleted; the company-choice token's single use counts them (ADR 0079)", p, m)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if examined == 0 {
		t.Fatal("no source file examined: the gate scanned nothing")
	}
	repo := mustReadFile(t, filepath.Join(root, "internal/identity/domain/refreshtoken/repository.go"))
	if m := regexp.MustCompile(`(?m)^\s+(Delete|Remove|Purge)[A-Za-z]*\(`).FindString(repo); m != "" {
		t.Errorf("refreshtoken.Repository has %q: families are revoked, never deleted (ADR 0079)", strings.TrimSpace(m))
	}
}

// scannedForFamilyDeletes reports whether p can carry SQL that runs against the database: Go, SQL,
// a shell script, a container or compose file.
func scannedForFamilyDeletes(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".go", ".sql", ".sh", ".yml", ".yaml":
		return true
	}
	return filepath.Base(p) == "Dockerfile"
}
