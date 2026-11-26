package architecture_test

import (
	"strconv"
	"strings"
	"testing"
)

// goose runs without allow-missing: once a database has applied version V, a new file numbered
// below V is a "missing migration" and the migrator refuses to start. G4 shipped 20261126100002
// after 20261126000051, so the range between them is closed for good: a new migration is numbered
// above the highest one already released (today 20261126100002), never "the next consecutive
// number" of an older block.
//
// arch-test:no-negative-fixture (the closed range is a fixed pair of version numbers, not a pattern over source text; a fixture would itself be a migration inside the closed range)
func TestArch_MigrationVersionsNeverFillAGapBelowAReleasedOne(t *testing.T) {
	const (
		lowerBlockTop = 20261126000051 // the last file of the block numbered 0000NN
		upperBlockLow = 20261126100001 // the first file of the block numbered 1000NN
	)
	entries, err := readDirSafe(migrationsDir(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".sql") {
			continue
		}
		version, _, ok := strings.Cut(name, "_")
		if !ok {
			continue
		}
		v, err := strconv.ParseInt(version, 10, 64)
		if err != nil {
			t.Errorf("%s: version prefix is not a number", name)
			continue
		}
		if v > lowerBlockTop && v < upperBlockLow {
			t.Errorf("%s: version %d sits in the closed range (%d, %d): a database that applied %d would refuse it. Number it above the highest released version", name, v, lowerBlockTop, upperBlockLow, upperBlockLow)
		}
	}
}
