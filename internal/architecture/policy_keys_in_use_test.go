// Switch liveness (roadmap 1.23): the settings API says in_use per key, so the
// flag must follow the code. A reader of a policy key names it on a
// "// policy-reads: <key> ..." line beside the read; a selector scan cannot do
// it, readers take whole groups or hand the policy to commercepolicy.

package architecture_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
)

var policyReadsMarker = regexp.MustCompile(`(?m)^\s*// policy-reads: (.+?)\s*$`)

// policyReadMarkers maps each key named by a marker to the files naming it. The
// policy's own definition and its owner module are not readers.
func policyReadMarkers(t *testing.T) map[string][]string {
	t.Helper()
	root := internalDir(t)
	out := map[string][]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "common/commercepolicy" || rel == "companysettings" || rel == "architecture" || d.Name() == "db" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path) //nolint:gosec // repo source
		if err != nil {
			return err
		}
		for _, m := range policyReadsMarker.FindAllSubmatch(src, -1) {
			for key := range strings.FieldsSeq(string(m[1])) {
				out[key] = append(out[key], rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
	return out
}

func TestPolicyKeys_InUseKeysHaveAReader(t *testing.T) {
	t.Parallel()
	read := policyReadMarkers(t)
	for _, s := range commercepolicy.Describe() {
		if s.InUse && len(read[s.Key]) == 0 {
			t.Errorf("%s is in_use but no \"// policy-reads:\" marker names it: mark the reader, or set InUse false", s.Key)
		}
	}
}

func TestPolicyKeys_UnusedKeysHaveNoReader(t *testing.T) {
	t.Parallel()
	read := policyReadMarkers(t)
	for _, s := range commercepolicy.Describe() {
		if !s.InUse && len(read[s.Key]) > 0 {
			t.Errorf("%s is read by %v: flip InUse in the commit that reads it", s.Key, read[s.Key])
		}
	}
}

func TestPolicyKeys_MarkersNameRegistryKeys(t *testing.T) {
	t.Parallel()
	known := map[string]bool{}
	for _, s := range commercepolicy.Describe() {
		known[s.Key] = true
	}
	read := policyReadMarkers(t)
	if len(read) == 0 {
		t.Fatal("no policy-reads marker found: the scan is broken")
	}
	for key, files := range read {
		if !known[key] {
			t.Errorf("%v: policy-reads names %q, which is not a setting", files, key)
		}
	}
}
