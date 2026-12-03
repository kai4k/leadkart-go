package subscribers_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

// GOR-M8: every source type a subscriber writes maps to a web target (a page or a record), and every
// subscriber names its source through the exported constants: a new source type cannot ship notices
// with no target unnoticed.
func TestEverySourceTypeHasATarget(t *testing.T) {
	t.Parallel()
	const record = "0190a000-0000-7000-8000-0000000000a1"
	for _, st := range subscribers.SourceTypes() {
		got, ok := notification.TargetOf(st, record+":2026-12-03")
		require.True(t, ok, "source type %q has no target", st)
		require.Contains(t, notification.TargetKinds(), got.Kind, st)
	}
	literal := regexp.MustCompile(`SourceEntityType:\s*"`)
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		require.NoError(t, err)
		require.False(t, literal.Match(src), "%s names a source type as a bare string; use the Source* constants", f)
	}
}
