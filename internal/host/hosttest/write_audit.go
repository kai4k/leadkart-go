package hosttest

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"go.opentelemetry.io/otel/sdk/metric"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/host"
)

// WritePayloadOf decodes a write row's payload.
func WritePayloadOf(t *testing.T, e audit.Entry) map[string]any { // arch-test:bare-any-generic — a free-form payload in a test
	t.Helper()
	var p map[string]any // arch-test:bare-any-generic — a free-form payload in a test
	if err := json.Unmarshal(e.Payload.JSON(), &p); err != nil {
		t.Fatalf("payload %s: %v", e.Payload, err)
	}
	return p
}

// NewTestWriteRecorder builds a write recorder over w, with its metric reader and log buffer.
func NewTestWriteRecorder(t *testing.T, w host.StrictAuditWriter) (authn.WriteRecorder, *metric.ManualReader, *bytes.Buffer) {
	t.Helper()
	reader := metric.NewManualReader()
	mp := metric.NewMeterProvider(metric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.WithoutCancel(t.Context())) }) // the test context is canceled by now
	logs := &bytes.Buffer{}
	return host.NewWriteRecorder(w, slog.New(slog.NewTextHandler(logs, nil)), mp.Meter("test")), reader, logs
}
