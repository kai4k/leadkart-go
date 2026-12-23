// kernel_arch_test.go — the closed classification of internal/common (design §4.9, ADR 0051).
//
// Every package under internal/common is on exactly one list:
//
//   - kernel leaves: pure published language and value types. Stdlib, uuid and other leaves
//     only; no interface with methods; no I/O.
//   - kernel protocols: a shared algorithm the kernel itself consumes through an interface it
//     declares (Vernon's Shared Kernel, co-owned by the modules named beside it).
//   - substrate: infrastructure every module uses (and the test helpers beside it).
//   - ports-only helpers: HTTP plumbing importable only from */ports and cmd.
//
// A new directory fails TestArch_CommonPackagesAreClassified until it joins a list, with an
// ADR 0051 amendment line.

package architecture_test

import (
	"go/ast"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The four lists are read from the packages themselves: each package under internal/common carries one
// `//lk:kernel <class> <reason>` directive line in its kernel.go, above the package clause, where class is
// leaf (pure published language), protocol (a shared algorithm co-owned by named modules), substrate
// (infrastructure every module uses) or ports-only (HTTP plumbing importable only from */ports and cmd).
// The map key is the path under internal/common, the value the reason.
var kernelLeaves, kernelProtocols, kernelSubstrate, kernelPortsOnly = loadKernelLists()

var kernelDirectiveRE = regexp.MustCompile(`(?m)^//lk:kernel (leaf|protocol|substrate|ports-only) (\S.*)$`)

// loadKernelLists reads the directives off the repo's internal/common tree at test start.
func loadKernelLists() (leaves, protocols, substrate, portsOnly map[string]string) {
	leaves, protocols, substrate, portsOnly = map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	root := wd
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		if parent := filepath.Dir(root); parent != root {
			root = parent
			continue
		}
		panic("go.mod not found above " + wd)
	}
	common := filepath.Join(root, "internal", "common")
	err = filepath.WalkDir(common, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		src, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		m := kernelDirectiveRE.FindSubmatch(src)
		if m == nil {
			return nil
		}
		rel, _ := filepath.Rel(common, filepath.Dir(path))
		rel = filepath.ToSlash(rel)
		target := map[string]map[string]string{"leaf": leaves, "protocol": protocols, "substrate": substrate, "ports-only": portsOnly}[string(m[1])]
		target[rel] = string(m[2])
		return nil
	})
	if err != nil {
		panic(err)
	}
	return
}

// kernelClassOf names the list a path under internal/common is on, or "".
func kernelClassOf(p string) string {
	switch {
	case kernelLeaves[p] != "":
		return "leaf"
	case kernelProtocols[p] != "":
		return "protocol"
	case kernelSubstrate[p] != "":
		return "substrate"
	case kernelPortsOnly[p] != "":
		return "ports-only"
	}
	return ""
}

// commonPackageOf returns the path under internal/common an import names, if it does.
func commonPackageOf(imp string) (string, bool) {
	return strings.CutPrefix(imp, goModule+"internal/common/")
}

// TestArch_CommonPackagesAreClassified fails on a package under internal/common that is on
// no list, or on more than one.
func TestArch_CommonPackagesAreClassified(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_CommonPackagesAreClassified", checkCommonPackagesAreClassified)
}

func checkCommonPackagesAreClassified(t *testing.T, root, ext string) []finding {
	t.Helper()
	classes := map[string]map[string]bool{} // dir -> classes its directives name
	walkSources(t, root, "internal/common", ext, true, func(rel string, src []byte) {
		dir := filepath.ToSlash(filepath.Dir(rel))
		if classes[dir] == nil {
			classes[dir] = map[string]bool{}
		}
		for _, m := range kernelDirectiveRE.FindAllSubmatch(src, -1) {
			classes[dir][string(m[1])] = true
		}
	})
	var out []finding
	for dir, cs := range classes {
		switch len(cs) {
		case 0:
			out = append(out, finding{key: dir, msg: "on no kernel list; add a `//lk:kernel <class> <reason>` line to a kernel.go in it, with an ADR 0051 line"})
		case 1:
		default:
			out = append(out, finding{key: dir, msg: "names more than one kernel class"})
		}
	}
	return out
}

// TestArch_KernelLeavesArePure fails when a kernel leaf imports anything but the stdlib (never its
// I/O and logging packages: database/sql, net, net/http, os, os/exec, io/fs, log/slog),
// github.com/google/uuid and other leaves, or declares an interface with methods used other than
// as a type-parameter constraint (a port: it belongs to its consumer). It replaces the leaf map
// TestArch_DomainHasNoInfraImports kept; that gate admits only the leaves with no import finding
// here.
func TestArch_KernelLeavesArePure(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_KernelLeavesArePure", checkKernelLeavesArePure)
}

// leafIODenylist are stdlib packages that do I/O (or log): a kernel leaf never imports them.
var leafIODenylist = map[string]bool{
	"database/sql": true,
	"net":          true,
	"net/http":     true,
	"os":           true,
	"os/exec":      true,
	"io/fs":        true,
	"log/slog":     true,
}

func checkKernelLeavesArePure(t *testing.T, root, ext string) []finding {
	t.Helper()
	files := map[string][]*ast.File{} // leaf dir -> files
	rels := map[*ast.File]string{}
	walkSources(t, root, "internal/common", ext, false, func(rel string, src []byte) {
		dir := filepath.ToSlash(filepath.Dir(rel))
		if kernelLeaves[strings.TrimPrefix(dir, "internal/common/")] == "" {
			return
		}
		if f := parseSource(t, rel, src); f != nil {
			files[dir] = append(files[dir], f)
			rels[f] = rel
		}
	})
	var out []finding
	for _, fs := range files {
		ports := leafPorts(fs)
		for _, f := range fs {
			rel := rels[f]
			for _, imp := range importPaths(f) {
				if why := leafImportRefused(imp); why != "" {
					out = append(out, finding{key: rel + ":" + imp, msg: why})
				}
			}
			if ports[f] {
				out = append(out, finding{key: rel + ":interface", msg: "a kernel leaf declares no interface beyond its type-parameter constraints; the port belongs to its consumer"})
			}
		}
	}
	return out
}

// leafImportRefused explains why a kernel leaf may not import imp, or returns "".
func leafImportRefused(imp string) string {
	switch {
	case leafIODenylist[imp]:
		return "a kernel leaf does no I/O and does not log"
	case isStdlib(imp), imp == "github.com/google/uuid":
		return ""
	}
	if cp, ok := commonPackageOf(imp); ok && kernelLeaves[cp] != "" {
		return ""
	}
	return "a kernel leaf imports only the stdlib, uuid and other leaves"
}

// leafPorts reports, per file of one package, whether it declares an interface with methods that
// is used other than as a type-parameter constraint (a port), or uses an anonymous one so.
func leafPorts(fs []*ast.File) map[*ast.File]bool {
	declared := map[string]*ast.File{} // named interfaces with methods -> declaring file
	for _, f := range fs {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, s := range gd.Specs {
				if ts, ok := s.(*ast.TypeSpec); ok {
					if it, ok := ts.Type.(*ast.InterfaceType); ok && hasMethods(it) {
						declared[ts.Name.Name] = f
					}
				}
			}
		}
	}
	out := map[*ast.File]bool{}
	for _, f := range fs {
		var constraints []ast.Node // type-parameter lists
		var specs []*ast.TypeSpec  // the named interfaces' own declarations
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncType:
				if x.TypeParams != nil {
					constraints = append(constraints, x.TypeParams)
				}
			case *ast.TypeSpec:
				if x.TypeParams != nil {
					constraints = append(constraints, x.TypeParams)
				}
				if declared[x.Name.Name] == f {
					specs = append(specs, x)
				}
			}
			return true
		})
		within := func(n ast.Node, outer []ast.Node) bool {
			for _, o := range outer {
				if n.Pos() >= o.Pos() && n.End() <= o.End() {
					return true
				}
			}
			return false
		}
		var specNodes []ast.Node
		for _, s := range specs {
			specNodes = append(specNodes, s)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Ident:
				if df, ok := declared[x.Name]; ok && !within(x, constraints) && !within(x, specNodes) {
					out[df] = true
				}
			case *ast.InterfaceType:
				if hasMethods(x) && !within(x, constraints) && !within(x, specNodes) {
					out[f] = true
				}
			}
			return true
		})
	}
	return out
}

// hasMethods reports whether an interface type declares a method (a type-set constraint does
// not).
func hasMethods(it *ast.InterfaceType) bool {
	for _, m := range it.Methods.List {
		if _, ok := m.Type.(*ast.FuncType); ok {
			return true
		}
	}
	return false
}

// TestArch_PortsOnlyHelpersImportedFromPorts fails when a ports-only helper is imported from
// outside internal/*/ports and cmd.
func TestArch_PortsOnlyHelpersImportedFromPorts(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_PortsOnlyHelpersImportedFromPorts", checkPortsOnlyHelpersImportedFromPorts)
}

func checkPortsOnlyHelpersImportedFromPorts(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		mod, rest, _ := internalModuleOf(goModule + rel)
		if mod == "architecture" {
			return
		}
		if mod != "common" && (rest == "ports" || strings.HasPrefix(rest, "ports/")) {
			return
		}
		if mod == "common" && kernelPortsOnly[strings.TrimPrefix(filepath.ToSlash(filepath.Dir(rel)), "internal/common/")] != "" {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		for _, imp := range importPaths(f) {
			cp, ok := commonPackageOf(imp)
			if !ok || kernelPortsOnly[cp] == "" {
				continue
			}
			out = append(out, finding{key: rel + ":" + imp, msg: "a ports-only helper is imported only from */ports and cmd"})
		}
	})
	return out
}

// listKernel renders a list's keys for a log line.
func listKernel(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return strings.Join(keys, ", ")
}

// impureKernelLeaves are the kernel leaves (paths under internal/common) with an import
// TestArch_KernelLeavesArePure refuses. An interface finding does not count: a
// port declared in the wrong place is not I/O.
func impureKernelLeaves(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, f := range checkKernelLeavesArePure(t, repoRoot(t), ".go") {
		rel, sym, _ := strings.Cut(f.key, ":")
		if sym == "interface" {
			continue
		}
		out[strings.TrimPrefix(filepath.ToSlash(filepath.Dir(rel)), "internal/common/")] = true
	}
	return out
}
