package architecture_test

import (
	"path"
	"slices"
	"strings"
	"testing"
)

// ADR 0089 (list sort and filter) §4: list specs are sealed only where they are used. cmd/api serves
// the lists and seals them; cmd/worker reads no list, so it links no module's HTTP ports package (a
// module's `internal/<m>/ports`, which carries its list specs and handlers), directly or through
// another package (internal/host/listregistry imports every one). Its event subscribers live in
// `internal/<m>/ports/subscribers` and are allowed. A future worker-side list reader (an async export)
// seals in the worker when it lands, and changes this rule in the same commit.
func TestArch_WorkerLinksNoPortsPackage(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_WorkerLinksNoPortsPackage", checkWorkerLinksNoPortsPackage)
}

// checkWorkerLinksNoPortsPackage reports "cmd/worker:internal/<m>/ports" for each module ports package
// in cmd/worker's production import closure (within this module: the cmd, internal, api and scripts
// trees; generated and integration-tagged files aside), naming the chain that reaches it. The closure
// runs through every package, a module's allowed ports/subscribers included.
func checkWorkerLinksNoPortsPackage(t *testing.T, root, ext string) []finding {
	t.Helper()
	imports := map[string][]string{} // package dir -> module-internal import paths (relative)
	for _, sub := range []string{"cmd", "internal", "internal/host", "api", "scripts"} {
		walkSources(t, root, sub, ext, false, func(rel string, src []byte) {
			f := parseSource(t, rel, src)
			if f == nil {
				return
			}
			dir := path.Dir(rel)
			for _, p := range importPaths(f) {
				if rest, ok := strings.CutPrefix(p, goModule); ok && !slices.Contains(imports[dir], rest) {
					imports[dir] = append(imports[dir], rest)
				}
			}
		})
	}
	const start = "cmd/worker"
	via := map[string]string{start: ""}
	queue := []string{start}
	var out []finding
	for len(queue) > 0 {
		pkg := queue[0]
		queue = queue[1:]
		for _, dep := range imports[pkg] {
			if _, seen := via[dep]; seen {
				continue
			}
			via[dep] = pkg
			queue = append(queue, dep)
			if modulePortsRE.MatchString(goModule + dep) {
				chain := []string{dep}
				for p := pkg; p != ""; p = via[p] {
					chain = append([]string{p}, chain...)
				}
				out = append(out, finding{key: start + ":" + dep, msg: "cmd/worker links a module's HTTP ports package (" + strings.Join(chain, " -> ") + "): the worker reads no list and seals none; import its ports/subscribers only"})
			}
		}
	}
	return out
}
