package architecture_test

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// goose runs without allow-missing: once a database has applied version V, a migration numbered
// below V that it has not applied is a "missing migration" and the migrator refuses to start. G4
// shipped 20261126100002 after 20261126000051, which closed that whole range for good; the next such
// trap would not have been caught by a guard that knew only that one gap.
//
// The guard is general: testdata/released_migrations.txt lists every version some database has
// applied. A migration file that is NOT listed (a new one) must be numbered above the highest listed
// version, whatever block it belongs to. A listed version must still exist (a released migration is
// never deleted or renumbered).

// unreleasedBelowMark returns the files (versions) that are not released and sit below the highest
// released version, and the released versions that no longer have a file.
func unreleasedBelowMark(files, released []int64) (below, missing []int64) {
	mark := int64(0)
	for _, v := range released {
		mark = max(mark, v)
	}
	for _, v := range files {
		if !slices.Contains(released, v) && v < mark {
			below = append(below, v)
		}
	}
	for _, v := range released {
		if !slices.Contains(files, v) {
			missing = append(missing, v)
		}
	}
	return below, missing
}

func TestMeta_UnreleasedBelowMark_FindsTheTrap(t *testing.T) {
	t.Parallel()
	released := []int64{10, 20, 30}
	for name, tc := range map[string]struct {
		files          []int64
		below, missing []int64
	}{
		"a new file above the mark is fine":               {[]int64{10, 20, 30, 40}, nil, nil},
		"a new file in an old block, below the mark":      {[]int64{10, 20, 25, 30}, []int64{25}, nil},
		"a new file below the oldest released version":    {[]int64{5, 10, 20, 30}, []int64{5}, nil},
		"a released file that was deleted":                {[]int64{10, 30, 40}, nil, []int64{20}},
		"nothing released yet accepts every number":       {[]int64{1, 2}, nil, nil},
		"an empty directory against an empty release set": {nil, nil, nil},
	} {
		rel := released
		if name == "nothing released yet accepts every number" || name == "an empty directory against an empty release set" {
			rel = nil
		}
		below, missing := unreleasedBelowMark(tc.files, rel)
		if !slices.Equal(below, tc.below) || !slices.Equal(missing, tc.missing) {
			t.Errorf("%s: below %v missing %v, want below %v missing %v", name, below, missing, tc.below, tc.missing)
		}
	}
}

// arch-test:no-negative-fixture (the guard's negative cases are the table of TestMeta_UnreleasedBelowMark_FindsTheTrap, which exercises the pure function this test applies to the real directory; a fixture would itself be a migration file)
func TestArch_UnreleasedMigrationsSitAboveTheReleasedHighWaterMark(t *testing.T) {
	entries, err := readDirSafe(migrationsDir(t))
	if err != nil {
		t.Fatal(err)
	}
	var files []int64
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
		files = append(files, v)
	}
	raw, err := readFileBytes(filepath.Join(repoRoot(t), "internal", "architecture", "testdata", "released_migrations.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var released []int64
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		v, err := strconv.ParseInt(line, 10, 64)
		if err != nil {
			t.Fatalf("released_migrations.txt: %q is not a version number", line)
		}
		released = append(released, v)
	}
	mark := int64(0)
	for _, v := range released {
		mark = max(mark, v)
	}
	below, missing := unreleasedBelowMark(files, released)
	for _, v := range below {
		t.Errorf("migration %d is not released and sits below the released high-water mark %d: a database that applied %d would refuse it as missing. Number it above %d", v, mark, mark, mark)
	}
	for _, v := range missing {
		t.Errorf("released migration %d has no file: a released migration is never deleted or renumbered", v)
	}
}
