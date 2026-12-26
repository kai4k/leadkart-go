// release_images_arch_test.go — a deploy must never be unpullable: every
// LeadKart service image docker/compose.prod.yml pulls has to be built and
// published by .github/workflows/release.yml, from a target that exists in
// docker/Dockerfile. The final review found the worker service in the compose
// file while the release matrix still built only api + migrate.
//
// Both files are parsed (YAML), not grepped; the comparison is a pure function
// with a self-test, so the gate itself cannot rot into always-green.
package architecture_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// composeImageRepoPrefix is the repository-name prefix every LeadKart image
// carries (ghcr.io/<org>/leadkart-go-<target>).
const composeImageRepoPrefix = "leadkart-go-"

// composeImageRef matches ${REGISTRY}/leadkart-go-api:${RELEASE:?...}, a ${VAR:-...} default
// or a literal reference, capturing the target name.
var composeImageRef = regexp.MustCompile(`leadkart-go-([a-z0-9]+)(?::(?:[A-Za-z0-9_.-]{1,128}|\$\{[^}]*\}))?\}?$`)

// composeLeadkartTargets returns the Dockerfile targets of every LeadKart
// image referenced by the compose document, keyed by service name.
func composeLeadkartTargets(t *testing.T, composeYAML []byte) map[string]string {
	t.Helper()
	var doc struct {
		Services map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(composeYAML, &doc); err != nil {
		t.Fatalf("parse compose: %v", err)
	}
	out := map[string]string{}
	for name, svc := range doc.Services {
		if !strings.Contains(svc.Image, composeImageRepoPrefix) {
			continue // postgres, redis: third-party images
		}
		m := composeImageRef.FindStringSubmatch(strings.TrimSpace(svc.Image))
		if m == nil {
			t.Fatalf("compose service %q image %q: cannot derive the %s<target> name", name, svc.Image, composeImageRepoPrefix)
		}
		out[name] = m[1]
	}
	return out
}

// releaseMatrixTargets returns the release workflow's build matrix targets.
func releaseMatrixTargets(t *testing.T, releaseYAML []byte) []string {
	t.Helper()
	var doc struct {
		Jobs map[string]struct {
			Strategy struct {
				Matrix struct {
					Target []string `yaml:"target"`
				} `yaml:"matrix"`
			} `yaml:"strategy"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(releaseYAML, &doc); err != nil {
		t.Fatalf("parse release workflow: %v", err)
	}
	var out []string
	for _, job := range doc.Jobs {
		out = append(out, job.Strategy.Matrix.Target...)
	}
	slices.Sort(out)
	return out
}

var dockerfileTargetRE = regexp.MustCompile(`(?mi)^FROM\s+\S+\s+AS\s+([a-z0-9_-]{1,64})\s*$`)

func dockerfileTargets(dockerfile []byte) []string {
	var out []string
	for _, m := range dockerfileTargetRE.FindAllStringSubmatch(string(dockerfile), -1) {
		out = append(out, m[1])
	}
	return out
}

// unreleasedComposeImages lists "service (target)" for every compose image
// whose target is not in the release matrix or not a Dockerfile target.
func unreleasedComposeImages(compose map[string]string, matrix, dockerTargets []string) []string {
	var bad []string
	for svc, target := range compose {
		if !slices.Contains(matrix, target) {
			bad = append(bad, svc+" ("+target+"): not built by release.yml")
		}
		if !slices.Contains(dockerTargets, target) {
			bad = append(bad, svc+" ("+target+"): no such target in docker/Dockerfile")
		}
	}
	slices.Sort(bad)
	return bad
}

// arch-test:no-negative-fixture (RED proof: TestMeta_ProdComposeImagesGateDetects feeds the comparison a compose file with an unreleased worker and an unknown target)
func TestArch_ProdComposeImagesAreReleased(t *testing.T) {
	root := repoRoot(t)
	read := func(rel string) []byte {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return b
	}
	compose := composeLeadkartTargets(t, read("docker/compose.prod.yml"))
	matrix := releaseMatrixTargets(t, read(".github/workflows/release.yml"))
	targets := dockerfileTargets(read("docker/Dockerfile"))

	// Floor: the gate is meaningless if it stops seeing the services.
	for _, want := range []string{"api", "worker", "migrate", "caddy"} {
		if !slices.Contains(slices.Collect(maps.Values(compose)), want) {
			t.Errorf("compose.prod.yml no longer references the %s image; the scan or the file changed shape", want)
		}
	}
	if bad := unreleasedComposeImages(compose, matrix, targets); len(bad) > 0 {
		t.Fatalf("compose.prod.yml pulls images the release does not publish:\n  %s", strings.Join(bad, "\n  "))
	}
}

func TestMeta_ProdComposeImagesGateDetects(t *testing.T) {
	const composeDoc = `
services:
  postgres: {image: "postgres:17-alpine"}
  api: {image: "${API_IMAGE:-ghcr.io/leadkart/leadkart-go-api:latest}"}
  worker: {image: "${WORKER_IMAGE:-ghcr.io/leadkart/leadkart-go-worker:latest}"}
  odd: {image: "${IMAGE_REGISTRY:?}/leadkart-go-reports:${LEADKART_RELEASE:?set it}"}
`
	got := composeLeadkartTargets(t, []byte(composeDoc))
	want := map[string]string{"api": "api", "worker": "worker", "odd": "reports"}
	if len(got) != len(want) {
		t.Fatalf("targets = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("targets[%s] = %q, want %q", k, got[k], v)
		}
	}
	const releaseDoc = `
jobs:
  build-and-push:
    strategy:
      matrix:
        target: [api, migrate]
`
	matrix := releaseMatrixTargets(t, []byte(releaseDoc))
	docker := dockerfileTargets([]byte("FROM x AS build\nFROM y AS api\nFROM y AS worker\n"))
	bad := unreleasedComposeImages(got, matrix, docker)
	joined := strings.Join(bad, "|")
	for _, frag := range []string{"worker (worker): not built by release.yml", "odd (reports): no such target"} {
		if !strings.Contains(joined, frag) {
			t.Errorf("gate missed %q in %v", frag, bad)
		}
	}
	if strings.Contains(joined, "api (api)") {
		t.Errorf("gate flagged a released image: %v", bad)
	}
	if got := unreleasedComposeImages(map[string]string{"api": "api"}, []string{"api"}, []string{"api"}); len(got) != 0 {
		t.Errorf("clean input flagged: %v", got)
	}
}

type workflowStep struct {
	ID    string         `yaml:"id"`
	Uses  string         `yaml:"uses"`
	Run   string         `yaml:"run"`
	If    string         `yaml:"if"`
	With  map[string]any `yaml:"with"`
	Loose any            `yaml:"continue-on-error"` //nolint:tagliatelle // GitHub Actions' key
}

type workflowJob struct {
	Needs       any            `yaml:"needs"`
	If          string         `yaml:"if"`
	Uses        string         `yaml:"uses"`
	Permissions any            `yaml:"permissions"`
	Secrets     any            `yaml:"secrets"`
	Env         any            `yaml:"env"`
	With        any            `yaml:"with"`
	Loose       any            `yaml:"continue-on-error"` //nolint:tagliatelle // GitHub Actions' key
	Steps       []workflowStep `yaml:"steps"`
	Strategy    struct {
		Matrix any `yaml:"matrix"`
	} `yaml:"strategy"`
}

var secretRead = regexp.MustCompile(`\bsecrets\s*(?:\.\s*(\w+)|\[)`)

// holdsRegistryCredential: the job's token may write packages (no declared
// permissions leaves that to a repository setting), or it reads a secret other
// than that token, whose reach nothing here bounds.
func holdsRegistryCredential(t *testing.T, workflowPerms, workflowEnv any, job workflowJob) bool {
	t.Helper()
	perms := job.Permissions
	if perms == nil {
		perms = workflowPerms
	}
	switch p := perms.(type) {
	case nil:
		return true
	case string:
		if p == "write-all" {
			return true
		}
	case map[string]any:
		if p["packages"] == "write" {
			return true
		}
	}
	text, err := yaml.Marshal([]any{workflowEnv, job})
	if err != nil {
		t.Fatalf("marshal job: %v", err)
	}
	for _, m := range secretRead.FindAllStringSubmatch(string(text), -1) {
		if m[1] != "GITHUB_TOKEN" {
			return true
		}
	}
	return job.Secrets == "inherit"
}

// blockingScans reads one job: which of its builds a failing Trivy step covers,
// the position of the last such step, and what is wrong with its builds and scans.
func blockingScans(job workflowJob) (complete bool, last int, faults []string) {
	built := map[string]bool{} // image-ref of each build's digest, true once scanned
	last = -1
	for i, step := range job.Steps {
		switch {
		case strings.HasPrefix(step.Uses, "docker/build-push-action@"):
			outputs, _ := step.With["outputs"].(string)
			if step.With["tags"] != nil || step.With["push"] != nil || !strings.Contains(outputs, "push-by-digest=true") {
				faults = append(faults, "push")
				continue
			}
			for _, field := range strings.Split(outputs, ",") {
				if name, ok := strings.CutPrefix(field, "name="); ok {
					built[name+"@${{ steps."+step.ID+".outputs.digest }}"] = false
				}
			}
		case strings.HasPrefix(step.Uses, "aquasecurity/trivy-action@"):
			ref, _ := step.With["image-ref"].(string)
			_, own := built[ref]
			if !own || step.With["exit-code"] != "1" || step.If != "" || step.Loose != nil || job.Loose != nil {
				faults = append(faults, "weak-scan")
				continue
			}
			built[ref], last = true, i
		}
	}
	complete = len(built) > 0 && !slices.Contains(slices.Collect(maps.Values(built)), false) &&
		!slices.Contains(faults, "weak-scan")
	return complete, last, faults
}

// checkReleaseTagsOnlyScannedImages: nothing may carry a release tag or
// signature before its scan passed. Every job of every workflow that holds a
// registry credential either builds by digest and scans that digest, or needs
// such a job over the same matrix.
func checkReleaseTagsOnlyScannedImages(t *testing.T, root, _ string) []finding {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*.y*ml"))
	if err != nil {
		t.Fatalf("list workflows: %v", err)
	}
	var out []finding
	holders := 0
	for _, file := range files {
		var doc struct {
			Permissions any                    `yaml:"permissions"`
			Env         any                    `yaml:"env"`
			Jobs        map[string]workflowJob `yaml:"jobs"`
		}
		if err := yaml.Unmarshal([]byte(mustReadFile(t, file)), &doc); err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for name, job := range doc.Jobs {
			if !holdsRegistryCredential(t, doc.Permissions, doc.Env, job) {
				continue
			}
			holders++
			id := filepath.Base(file) + "/" + name
			add := func(kind, msg string) { out = append(out, finding{key: id + ":" + kind, msg: id + ": " + msg}) }

			scansAll, lastScan, faults := blockingScans(job)
			for _, f := range faults {
				add(f, map[string]string{
					"push":      "the build must push by digest only, with no tags, so an unscanned image has no name",
					"weak-scan": "a Trivy step must fail the job (exit-code 1, no if, no continue-on-error) and scan the digest this job built",
				}[f])
			}

			needs, _ := job.Needs.([]any)
			if one, ok := job.Needs.(string); ok {
				needs = []any{one}
			}
			// An if: can replace the implicit "needs succeeded", so a gated job has none.
			gated := job.If == "" && slices.ContainsFunc(needs, func(n any) bool {
				dep := doc.Jobs[fmt.Sprint(n)]
				ok, _, _ := blockingScans(dep)
				return ok && reflect.DeepEqual(dep.Strategy.Matrix, job.Strategy.Matrix)
			})
			if gated {
				continue
			}
			if !scansAll {
				add("unscanned-publish", "can write to the registry without building and scanning its images or needing the job that does, over the same matrix")
				continue
			}
			for i, step := range job.Steps {
				if (step.Run != "" || strings.HasPrefix(step.Uses, "./")) && (i < lastScan || step.If != "") {
					add("unguarded-run", "a script runs with the registry credential before the scans passed; move it after them, without if:")
				}
			}
		}
	}
	return append(out, vacuous(holders, "jobs holding a registry credential")...)
}

func TestArch_ReleaseTagsOnlyScannedImages(t *testing.T) {
	runGate(t, "TestArch_ReleaseTagsOnlyScannedImages", checkReleaseTagsOnlyScannedImages)
}
