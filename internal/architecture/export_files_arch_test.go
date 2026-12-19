package architecture_test

import (
	"bytes"
	"strings"
	"testing"
)

// TestArch_OnlyTheExporterWritesFiles fails on a production file under internal/ or cmd/ that names
// the Content-Disposition header: a download goes through tablehttp.Exporter, which counts before it
// streams, holds a slot and a deadline, and leaves the export's audit note (ADR 0092). The documents
// ports, which serve one rendered document, are admitted by name.
func TestArch_OnlyTheExporterWritesFiles(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_OnlyTheExporterWritesFiles", checkOnlyTheExporterWritesFiles)
}

func checkOnlyTheExporterWritesFiles(t *testing.T, root, ext string) []finding {
	t.Helper()
	// Removed with the ITC-04 move onto the exporter.
	pendingUntilTask6 := map[string]bool{"internal/purchase/ports/itc04_csv.go": true}
	var out []finding
	for _, top := range []string{"internal", "cmd"} {
		walkSources(t, root, top, ext, false, func(rel string, src []byte) {
			if strings.HasPrefix(rel, "internal/common/tablehttp/") || strings.HasPrefix(rel, "internal/documents/ports/") {
				return
			}
			if pendingUntilTask6[rel] || !bytes.Contains(bytes.ToLower(src), []byte("content-disposition")) {
				return
			}
			out = append(out, finding{key: rel, msg: "send the file through tablehttp.Exporter"})
		})
	}
	return out
}
