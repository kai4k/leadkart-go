package architecture_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// An alert on a renamed metric never fires and nothing else notices, and promtool only tests the
// names the rule itself spells.

var (
	ruleMetricRE   = regexp.MustCompile(`\bleadkart_[a-z0-9_]+`)
	goMetricRE     = regexp.MustCompile(`"(leadkart\.[a-z0-9_.]+)"`)
	mdMetricRE     = regexp.MustCompile("`(leadkart\\.[a-z0-9_.]+)`")
	runbookInRepRE = regexp.MustCompile(`/blob/main/(docs/runbooks/[a-z-]+\.md)$`)
)

// promName is the instrument name after OTLP ingest, without the unit and type suffixes.
func promName(instrument string) string { return strings.ReplaceAll(instrument, ".", "_") }

func unknownMetrics(expr string, instruments map[string]bool) []string {
	var unknown []string
	for _, m := range ruleMetricRE.FindAllString(expr, -1) {
		if !instruments[m] && !instruments[strings.TrimSuffix(m, "_total")] {
			unknown = append(unknown, m)
		}
	}
	return unknown
}

func goInstruments(t *testing.T, root string) map[string]bool {
	t.Helper()
	found := map[string]bool{}
	require.NoError(t, filepath.WalkDir(filepath.Join(root, "internal"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range goMetricRE.FindAllStringSubmatch(string(raw), -1) {
			found[promName(m[1])] = true
		}
		return nil
	}))
	require.NotEmpty(t, found)
	return found
}

// An alert needs a metric the code emits, a severity and a runbook.
//
// arch-test:no-negative-fixture (TestMeta_AlertMetricGateDetects proves the metric matcher)
func TestArch_AlertRulesNameRealMetricsAndRunbooks(t *testing.T) {
	root := repoRoot(t)
	instruments := goInstruments(t, root)
	files, err := filepath.Glob(filepath.Join(root, "docker", "observability", "*", "*.rules.yaml"))
	require.NoError(t, err)
	require.NotEmpty(t, files)

	var exprs strings.Builder
	for _, f := range files {
		raw, err := os.ReadFile(f)
		require.NoError(t, err)
		var doc struct {
			Groups []struct {
				Rules []struct {
					Alert, Expr         string
					Labels, Annotations map[string]string
				}
			}
		}
		require.NoError(t, yaml.Unmarshal(raw, &doc), f)
		require.NotEmpty(t, doc.Groups, f)
		for _, g := range doc.Groups {
			for _, r := range g.Rules {
				exprs.WriteString(r.Expr + "\n")
				assert.Empty(t, unknownMetrics(r.Expr, instruments), "%s: no Go instrument has this name", r.Alert)
				assert.Contains(t, []string{"page", "ticket"}, r.Labels["severity"], r.Alert)
				assert.NotEmpty(t, r.Annotations["summary"], r.Alert)
				book := runbookInRepRE.FindStringSubmatch(r.Annotations["runbook_url"])
				if assert.NotNil(t, book, "%s: runbook_url", r.Alert) {
					assert.FileExists(t, filepath.Join(root, filepath.FromSlash(book[1])), r.Alert)
				}
			}
		}
	}

	checklist, err := os.ReadFile(filepath.Join(root, "docs", "deploy", "production-checklist.md"))
	require.NoError(t, err)
	_, section, ok := strings.Cut(string(checklist), "## Alerts to configure")
	require.True(t, ok)
	section, _, _ = strings.Cut(section, "\n## ")
	for _, m := range mdMetricRE.FindAllStringSubmatch(section, -1) {
		assert.Contains(t, exprs.String(), promName(m[1]), "the checklist asks for an alert on %s", m[1])
	}
}

func TestMeta_AlertMetricGateDetects(t *testing.T) {
	instruments := map[string]bool{"leadkart_jobs_discarded": true}
	assert.Empty(t, unknownMetrics("increase(leadkart_jobs_discarded_total[5m])", instruments))
	assert.Equal(t, []string{"leadkart_jobs_dropped_total"}, unknownMetrics("leadkart_jobs_dropped_total > 0", instruments))
}

// The collector is the one way telemetry leaves the host; nothing in Go depends on the wiring.
//
// arch-test:no-negative-fixture (presence check of the deployed config; `task ci:ops` runs the collector's own validation)
func TestArch_ProdComposeExportsTelemetry(t *testing.T) {
	root := repoRoot(t)
	read := func(parts ...string) []byte {
		raw, err := os.ReadFile(filepath.Join(append([]string{root}, parts...)...))
		require.NoError(t, err)
		return raw
	}
	var compose struct {
		Services map[string]struct {
			Image       string
			Environment map[string]string
		}
	}
	require.NoError(t, yaml.Unmarshal(read("docker", "compose.prod.yml"), &compose))
	for _, svc := range []string{"api", "worker"} {
		env := compose.Services[svc].Environment
		assert.Equal(t, "otel-collector:4317", env["LEADKART_OTEL__OTLP_ENDPOINT"], svc)
		assert.Equal(t, "leadkart-"+svc, env["LEADKART_OTEL__SERVICE_NAME"], svc)
	}
	image := compose.Services["otel-collector"].Image
	assert.Contains(t, image, "@sha256:")
	assert.Contains(t, string(read("Taskfile.yml")), "OTELCOL_IMAGE: "+image, "CI validates the deployed collector")

	var collector struct {
		Exporters map[string]struct{ Endpoint string }
	}
	require.NoError(t, yaml.Unmarshal(read("docker", "otel", "collector.yaml"), &collector))
	require.Len(t, collector.Exporters, 1)
	assert.Equal(t, "${env:GRAFANA_OTLP_ENDPOINT}", collector.Exporters["otlp_http"].Endpoint)
}
