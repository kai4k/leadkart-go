// ci_arch_coverage_test.go — Fitness functions gating CI vs Taskfile drift.
//
// FAANG reusable-workflow layout: ci.yml dispatches to _go-test.yml with
// `task-name: <task>`. Each job must supply the canonical task-name so
// Taskfile owns the command shape (Ford/Parsons/Kua: fitness function).

package architecture_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestArch_CIUnitJobInvokesTaskRunner asserts the unit job in ci.yml calls
// _go-test.yml with task-name: ci:test.
//
// arch-test:no-negative-fixture — assertion target is the shipping ci.yml.
func TestArch_CIUnitJobInvokesTaskRunner(t *testing.T) {
	t.Parallel()
	assertJobInvokesTask(t, "unit", "ci:test", "ci:test\\b")
}

// TestArch_CIArchJobInvokesTaskRunner asserts the architecture job in
// ci.yml calls _go-test.yml with task-name: ci:test:arch.
//
// arch-test:no-negative-fixture — assertion target is the shipping ci.yml.
func TestArch_CIArchJobInvokesTaskRunner(t *testing.T) {
	t.Parallel()
	assertJobInvokesTask(t, "architecture", "ci:test:arch", "ci:test:arch\\b")
}

// TestArch_CIIntegrationJobInvokesTaskRunner asserts the integration job calls
// _go-test.yml with task-name: ci:test:int:shard and declares strategy.matrix.
//
// arch-test:no-negative-fixture — assertion target is the shipping ci.yml.
func TestArch_CIIntegrationJobInvokesTaskRunner(t *testing.T) {
	t.Parallel()
	jobBlock := assertJobInvokesTask(t, "integration", "ci:test:int:shard", "ci:test:int:shard\\b")
	if !regexp.MustCompile(`(?m)^\s+strategy:\s*$`).MatchString(jobBlock) ||
		!regexp.MustCompile(`(?m)^\s+matrix:\s*$`).MatchString(jobBlock) {
		t.Errorf("ci.yml integration job MUST declare strategy.matrix for parallel module sharding (collapsing to a single runner regresses to 5+min wall-time per ADR-implicit fail-fast canon).")
	}
}

// TestArch_CIOpenAPIJobInvokesReusable asserts the openapi-lint job dispatches
// to _openapi.yml with no inline npx.
//
// arch-test:no-negative-fixture — assertion target is the shipping ci.yml.
func TestArch_CIOpenAPIJobInvokesReusable(t *testing.T) {
	t.Parallel()

	body := mustReadFile(t, filepath.Join(repoRootDir(t), ".github", "workflows", "ci.yml"))
	apiJob := extractCIJobBlock(t, body, "openapi-lint")
	if apiJob == "" {
		t.Fatalf("ci.yml: no `openapi-lint:` job present — the Spectral + OpenAPI lint job MUST exist; a deleted job is the violation, not a reason to pass")
	}

	if !regexp.MustCompile(`uses:\s*\./.github/workflows/_openapi\.yml`).MatchString(apiJob) {
		t.Errorf("ci.yml openapi-lint job MUST `uses: ./.github/workflows/_openapi.yml` (Spectral version is pinned via Taskfile SPECTRAL_VERSION).")
	}
	if regexp.MustCompile(`(?m)npx[^\n]*@latest\b`).MatchString(apiJob) {
		t.Errorf("ci.yml openapi-lint job MUST NOT use `npx ...@latest` — supply-chain anti-pattern (govulncheck canon).")
	}
}

// TestArch_CIReusableTestWorkflowInvokesTask asserts _go-test.yml invokes
// `task ${{ inputs.task-name }}` with no inline go test / gotestsum.
//
// arch-test:no-negative-fixture — assertion target is the shipping _go-test.yml.
func TestArch_CIReusableTestWorkflowInvokesTask(t *testing.T) {
	t.Parallel()

	body := mustReadFile(t, filepath.Join(repoRootDir(t), ".github", "workflows", "_go-test.yml"))

	if !regexp.MustCompile(`run:\s*task\s+\$\{\{\s*inputs\.task-name\s*\}\}`).MatchString(body) {
		t.Errorf("_go-test.yml MUST invoke `task ${{ inputs.task-name }}` (orchestrator passes task names; reusable workflow runs them).")
	}
	forbiddenLineRE := regexp.MustCompile(`(?m)^\s*(go\s+test\b|gotestsum\b|go\s+tool\s+gotestsum\b)`)
	if matches := forbiddenLineRE.FindAllString(body, -1); len(matches) > 0 {
		t.Errorf("_go-test.yml MUST NOT inline `go test` / `gotestsum` — Taskfile owns the command shape. Found %d:", len(matches))
		for _, m := range matches {
			t.Errorf("  forbidden: %q", strings.TrimSpace(m))
		}
	}
}

// assertJobInvokesTask asserts the named job dispatches to a reusable _*.yml
// workflow with task-name: expected. Returns the job block.
func assertJobInvokesTask(t *testing.T, jobName, expectedTask, taskRegex string) string {
	t.Helper()

	body := mustReadFile(t, filepath.Join(repoRootDir(t), ".github", "workflows", "ci.yml"))
	jobBlock := extractCIJobBlock(t, body, jobName)
	if jobBlock == "" {
		t.Fatalf("ci.yml: could not locate `%s:` job block", jobName)
	}

	if !regexp.MustCompile(`uses:\s*\./.github/workflows/_[a-z0-9-]+\.yml`).MatchString(jobBlock) {
		t.Errorf("ci.yml `%s` job MUST dispatch to a reusable workflow under .github/workflows/_*.yml.", jobName)
		return jobBlock
	}

	taskInputRE := regexp.MustCompile(`task-name:\s*` + taskRegex)
	if !taskInputRE.MatchString(jobBlock) {
		t.Errorf("ci.yml `%s` job MUST supply `task-name: %s` to the reusable workflow.", jobName, expectedTask)
	}

	forbiddenLineRE := regexp.MustCompile(`(?m)^\s*(go\s+test\b|gotestsum\b|go\s+tool\s+gotestsum\b)`)
	if matches := forbiddenLineRE.FindAllString(jobBlock, -1); len(matches) > 0 {
		t.Errorf("ci.yml `%s` job MUST NOT inline `go test` / `gotestsum` — dispatch to reusable workflow + task. Found %d:", jobName, len(matches))
		for _, m := range matches {
			t.Errorf("  forbidden: %q", strings.TrimSpace(m))
		}
	}
	return jobBlock
}

// extractCIJobBlock returns the lines for a named top-level CI job block.
func extractCIJobBlock(t *testing.T, body, name string) string {
	t.Helper()
	header := "\n  " + name + ":"
	idx := strings.Index(body, header)
	if idx < 0 {
		return ""
	}
	rest := body[idx+1:]
	endRE := regexp.MustCompile(`(?m)^  [a-z][a-zA-Z0-9_-]+:\s*$`)
	loc := endRE.FindStringIndex(rest[len("  "+name+":"):])
	if loc == nil {
		return rest
	}
	return rest[:len("  "+name+":")+loc[0]]
}

// mustReadFile reads a file, fataling the test on error.
func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // arch-test fixture path
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

// repoRootDir returns the repo root by walking up until go.mod is found.
func repoRootDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("repoRootDir: walked to filesystem root without finding go.mod (started at %s)", wd)
		}
		dir = parent
	}
}

// TestArch_ArchTasksRunEveryPackage: a gate or a spec test runs wherever it lives, so both
// arch tasks of the Taskfile test ./..., never a hand-kept package list.
func TestArch_ArchTasksRunEveryPackage(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_ArchTasksRunEveryPackage", checkArchTasksRunEveryPackage)
}

func checkArchTasksRunEveryPackage(t *testing.T, root, _ string) []finding {
	t.Helper()
	body := strings.ReplaceAll(mustReadFile(t, filepath.Join(root, "Taskfile.yml")), "\r\n", "\n")
	nextTask := regexp.MustCompile(`(?m)^  \S`)
	archRun := regexp.MustCompile(`(?m)^\s*- .*\^Test\(Arch\|Meta\)_.*$`)
	var out []finding
	for _, task := range []string{"test:arch", "ci:test:arch"} {
		_, block, found := strings.Cut(body, "\n  "+task+":\n")
		if loc := nextTask.FindStringIndex(block); loc != nil {
			block = block[:loc[0]]
		}
		runs := archRun.FindAllString(block, -1)
		if !found || len(runs) == 0 {
			out = append(out, finding{key: "Taskfile.yml:" + task, msg: "the task runs no Test(Arch|Meta)_ tests"})
		}
		for _, run := range runs {
			if !strings.HasSuffix(strings.TrimSpace(run), " ./...") {
				out = append(out, finding{key: "Taskfile.yml:" + task, msg: "the arch run must test ./..., not a package list"})
			}
		}
	}
	return out
}

// TestArch_EveryModuleWithIntegrationTestsHasACIShard: every package of the repository that has
// integration tests is under the pkg of a ci.yml integration matrix row; otherwise its tests run
// only on a developer machine (review G2i S2).
func TestArch_EveryModuleWithIntegrationTestsHasACIShard(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryModuleWithIntegrationTestsHasACIShard", checkEveryIntegrationPackageHasACIShard)
}

func checkEveryIntegrationPackageHasACIShard(t *testing.T, root, ext string) []finding {
	t.Helper()
	ci := mustReadFile(t, filepath.Join(root, ".github", "workflows", "ci.yml"))
	var shards []string
	for _, m := range regexp.MustCompile(`pkg:\s*\./([\w./-]*?)/\.\.\.`).FindAllStringSubmatch(extractCIJobBlock(t, ci, "integration"), -1) {
		shards = append(shards, m[1])
	}
	tagRE := regexp.MustCompile(`(?m)^//go:build\s+.*\bintegration\b`)
	missing := map[string]bool{}
	examined := 0
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata" || d.Name() == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, "_test"+ext) || (!strings.HasSuffix(p, "_integration_test"+ext) && !tagRE.MatchString(mustReadFile(t, p))) {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		examined++
		dir := filepath.ToSlash(rel)
		if !slices.ContainsFunc(shards, func(s string) bool { return dir == s || strings.HasPrefix(dir, s+"/") }) {
			missing[dir] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	out := vacuous(examined, "integration test file")
	for dir := range missing {
		out = append(out, finding{key: dir, msg: "has integration tests but no ci.yml integration matrix row covers ./" + dir + ": they never run in CI"})
	}
	return out
}

// checkArchitectureCIJobAlwaysRuns: the arch gates read the spec, the
// Dockerfile, workflows and ADRs, so no path filter may skip them on a PR.
func checkArchitectureCIJobAlwaysRuns(t *testing.T, root, _ string) []finding {
	t.Helper()
	var doc struct {
		On struct {
			PullRequest map[string]any `yaml:"pull_request"`
		} `yaml:"on"`
		Jobs map[string]map[string]any `yaml:"jobs"`
	}
	raw := mustReadFile(t, filepath.Join(root, ".github", "workflows", "ci.yml"))
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("parse ci workflow: %v", err)
	}
	var out []finding
	for _, key := range []string{"paths", "paths-ignore"} {
		if doc.On.PullRequest[key] != nil {
			out = append(out, finding{key: "pull_request:paths", msg: "pull_request." + key + " skips the whole workflow, architecture included"})
		}
	}
	job, ok := doc.Jobs["architecture"]
	if !ok {
		return append(out, finding{key: "architecture:missing", msg: "ci.yml has no architecture job"})
	}
	if job["if"] != nil || job["needs"] != nil {
		out = append(out, finding{key: "architecture:gated", msg: "the architecture job must run on every pull request: no if, no needs"})
	}
	return out
}

func TestArch_ArchitectureCIJobAlwaysRuns(t *testing.T) {
	runGate(t, "TestArch_ArchitectureCIJobAlwaysRuns", checkArchitectureCIJobAlwaysRuns)
}

// checkSqlcCheckComparesGeneratedCode: regenerate-then-`git diff` passes for a
// generated file git does not track yet; `sqlc diff` compares what is there.
func checkSqlcCheckComparesGeneratedCode(t *testing.T, root, _ string) []finding {
	t.Helper()
	var doc struct {
		Tasks map[string]struct {
			Cmds []any `yaml:"cmds"`
		} `yaml:"tasks"`
	}
	if err := yaml.Unmarshal([]byte(mustReadFile(t, filepath.Join(root, "Taskfile.yml"))), &doc); err != nil {
		t.Fatalf("parse Taskfile: %v", err)
	}
	if !slices.Equal(doc.Tasks["sqlc:check"].Cmds, []any{"go tool sqlc diff"}) {
		return []finding{{key: "sqlc:check", msg: "task sqlc:check must be exactly `go tool sqlc diff`"}}
	}
	return nil
}

func TestArch_SqlcCheckComparesGeneratedCode(t *testing.T) {
	runGate(t, "TestArch_SqlcCheckComparesGeneratedCode", checkSqlcCheckComparesGeneratedCode)
}
