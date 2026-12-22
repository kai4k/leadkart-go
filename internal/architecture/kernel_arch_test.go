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
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// kernelLeaves are the pure packages; the key is the path under internal/common.
// arch-relaxation: TestArch_CommonPackagesAreClassified | Kernel list 1, the pure leaf packages every module may import, one line each (ADR 0051 amended; Vernon IDDD ch. 13 Shared Kernel). Each leaf is held pure by TestArch_KernelLeavesArePure.
var kernelLeaves = map[string]string{
	"errs":            "error kinds",
	"ids":             "typed-ID factories",
	"slug":            "slug value object",
	"email":           "email value object",
	"phone":           "phone value object",
	"pan":             "PAN value object",
	"gst":             "GSTIN value object",
	"gststate":        "the frozen table of states and their GST codes",
	"postaladdress":   "postal address value object",
	"druglicence":     "drug licence value object",
	"pagination":      "cursor and page values",
	"tenancy":         "tenant id value",
	"money":           "paise arithmetic",
	"expiry":          "Drugs and Cosmetics Rules label reading; four modules",
	"gsttax":          "GST arithmetic; Orders and Purchase",
	"commercepolicy":  "companysettings' published language (ADR 0070)",
	"parcel":          "the carrier value object Orders and Dispatch agree on",
	"textlimit":       "the one free-text length rule",
	"fieldcheck":      "the constructor field checks (uuid, text, positive amount, calendar date); Orders and Purchase",
	"humantext":       "the one rule for text people type that others read",
	"lifecycle":       "the ?status= filter every inactive-not-deleted list shares",
	"completeness":    "the gap and note published shape",
	"homefacts":       "the Home read-contract values",
	"leadscope":       "Reach, Scope and the pure visibility rule",
	"hierarchy":       "Node and pure tree helpers",
	"bulkimport":      "the bulk-import published language",
	"drugschedule":    "drug schedule table",
	"refdata/pincode": "the pincode table",
	"leadcontact":     "the Contact value Orders, Dispatch and Home read (its ports moved to their consumers)",
	"settlement":      "the oldest-first settlement rule and the apply-credit refusal vocabulary; Orders and Purchase",
	"authorship":      "the house author pair's one shared rule; Orders and Purchase",
	"listquery":       "list query grammar: sort, multi-value, ranges, search (ADR 0089)",
	"reportperiod":    "report periods, return periods and report caps (ADR 0092)",
	"amountwords":     "rupees in Indian words for printed documents and the invoice read; Documents and Orders",
}

// kernelProtocols are shared algorithms co-owned by the modules named.
// arch-relaxation: TestArch_CommonPackagesAreClassified | Kernel list 2, protocols co-owned by the modules named (ADR 0051 amended).
var kernelProtocols = map[string]string{
	"handover":     "ADR 0077: identity, crm, tasks",
	"bulktransfer": "ADR 0076 L6: crm, tasks",
}

// kernelSubstrate is the infrastructure every module uses.
// arch-relaxation: TestArch_CommonPackagesAreClassified | Kernel list 3, the infrastructure every module uses (ADR 0051 amended).
var kernelSubstrate = map[string]string{
	"pg":                      "transactor",
	"pg/rlstest":              "test helper",
	"faketest":                "test helper: the generated values every test shares (gofakeit)",
	"pagination/bindtest":     "test helper: the foreign-cursor check every bound list owes",
	"pgconv":                  "pgtype conversions",
	"pgtest":                  "test container",
	"messaging":               "Watermill wrapper",
	"messaging/messagingtest": "test helper",
	"cache":                   "cache wrapper",
	"jobs":                    "river wrapper",
	"obs":                     "telemetry",
	"config":                  "configuration",
	"httpmw":                  "HTTP middleware",
	"httpanswer":              "problem writer",
	"openapi":                 "spec embedding",
	"listsqlgen":              "the list statement generator: keyset statements and the budgeted seek walk (LF-SB), run by each list's own go generate",
	"realtime":                "SSE hub",
	"realtime/realtimetest":   "test helper",
	"idempotency":             "idempotency store",
	"audit":                   "audit trail",
	"audit/audittest":         "test helper",
	"actor":                   "audit and outbox actor plumbing",
	"actclaim":                "acting-as claim",
	"csvsafe":                 "CSV-injection escape; one consumer today, recorded not hidden",
}

// kernelPortsOnly are helpers importable only from */ports and cmd.
// arch-relaxation: TestArch_CommonPackagesAreClassified | Kernel list 4, helpers importable only from ports and cmd (ADR 0051 amended).
var kernelPortsOnly = map[string]string{
	"completenesshttp": "completeness HTTP writers",
	"bulkimporthttp":   "bulk-import HTTP plumbing",
	"tablehttp":        "the column spec, report envelope and exporter (ADR 0092)",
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
	for _, list := range []map[string]string{kernelLeaves, kernelProtocols, kernelSubstrate, kernelPortsOnly} {
		paths := make([]string, 0, len(list))
		for k := range list {
			paths = append(paths, "internal/common/"+k)
		}
		requirePathsExist(t, repoRoot(t), "TestArch_CommonPackagesAreClassified", paths...)
	}
	runGate(t, "TestArch_CommonPackagesAreClassified", checkCommonPackagesAreClassified)
}

func checkCommonPackagesAreClassified(t *testing.T, root, ext string) []finding {
	t.Helper()
	dirs := map[string]bool{}
	walkSources(t, root, "internal/common", ext, true, func(rel string, _ []byte) {
		dirs[filepath.ToSlash(filepath.Dir(rel))] = true
	})
	var out []finding
	for dir := range dirs {
		p := strings.TrimPrefix(dir, "internal/common/")
		n := 0
		for _, list := range []map[string]string{kernelLeaves, kernelProtocols, kernelSubstrate, kernelPortsOnly} {
			if list[p] != "" {
				n++
			}
		}
		switch n {
		case 0:
			out = append(out, finding{key: dir, msg: "on no kernel list; classify it in kernel_arch_test.go with an ADR 0051 line"})
		case 1:
		default:
			out = append(out, finding{key: dir, msg: "on more than one kernel list"})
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
