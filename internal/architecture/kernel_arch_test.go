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
	"humantext":       "the one rule for text people type that others read",
	"lifecycle":       "the ?status= filter every inactive-not-deleted list shares",
	"completeness":    "the gap and note published shape",
	"homefacts":       "the Home read-contract values",
	"leadscope":       "Reach, Scope and the pure visibility rule",
	"hierarchy":       "Node and pure tree helpers",
	"bulkimport":      "the bulk-import published language",
	"drugschedule":    "drug schedule table",
	"indianfy":        "Indian number and name formatting",
	"refdata":         "reference-data tables; cmd/api seeds them",
	"refdata/pincode": "the pincode table",
	"leadcontact":     "the Contact value Orders, Dispatch and Home read (its ports moved to their consumers)",
}

// kernelProtocols are shared algorithms co-owned by the modules named.
var kernelProtocols = map[string]string{
	"handover":     "ADR 0077: identity, crm, tasks",
	"bulktransfer": "ADR 0076 L6: crm, tasks",
}

// kernelSubstrate is the infrastructure every module uses.
var kernelSubstrate = map[string]string{
	"pg":                          "transactor",
	"pg/rlstest":                  "test helper",
	"pgconv":                      "pgtype conversions",
	"pgtest":                      "test container",
	"messaging":                   "Watermill wrapper",
	"messaging/messagingtest":     "test helper",
	"cache":                       "cache wrapper",
	"jobs":                        "river wrapper",
	"obs":                         "telemetry",
	"config":                      "configuration",
	"httpmw":                      "HTTP middleware",
	"httpanswer":                  "problem writer",
	"openapi":                     "spec embedding",
	"realtime":                    "SSE hub",
	"realtime/realtimetest":       "test helper",
	"idempotency":                 "idempotency store",
	"audit":                       "audit trail",
	"audit/audittest":             "test helper",
	"actor":                       "audit and outbox actor plumbing",
	"actclaim":                    "acting-as claim",
	"csvsafe":                     "CSV-injection escape; one consumer today, recorded not hidden",
	"refdata/pincode/pincodetest": "test helper",
}

// kernelPortsOnly are helpers importable only from */ports and cmd.
var kernelPortsOnly = map[string]string{
	"completenesshttp": "completeness HTTP writers",
	"bulkimporthttp":   "bulk-import HTTP plumbing",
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
	runRatchetedGate(t, "TestArch_CommonPackagesAreClassified", checkCommonPackagesAreClassified)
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

// TestArch_KernelLeavesArePure fails when a kernel leaf imports anything but the stdlib,
// github.com/google/uuid and other leaves, or declares an interface with methods. It replaces
// the leaf map TestArch_DomainHasNoInfraImports kept.
func TestArch_KernelLeavesArePure(t *testing.T) {
	t.Parallel()
	runRatchetedGate(t, "TestArch_KernelLeavesArePure", checkKernelLeavesArePure)
}

func checkKernelLeavesArePure(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal/common", ext, false, func(rel string, src []byte) {
		p := strings.TrimPrefix(filepath.ToSlash(filepath.Dir(rel)), "internal/common/")
		if kernelLeaves[p] == "" {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		for _, imp := range importPaths(f) {
			if isStdlib(imp) || imp == "github.com/google/uuid" {
				continue
			}
			if cp, ok := commonPackageOf(imp); ok && kernelLeaves[cp] != "" {
				continue
			}
			out = append(out, finding{key: rel + ":" + imp, msg: "a kernel leaf imports only the stdlib, uuid and other leaves"})
		}
		ifaces := 0
		ast.Inspect(f, func(n ast.Node) bool {
			if it, ok := n.(*ast.InterfaceType); ok && hasMethods(it) {
				ifaces++
			}
			return true
		})
		if ifaces > 0 {
			out = append(out, finding{key: rel + ":interface", msg: "a kernel leaf declares no interface; the port belongs to its consumer"})
		}
	})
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
	runRatchetedGate(t, "TestArch_PortsOnlyHelpersImportedFromPorts", checkPortsOnlyHelpersImportedFromPorts)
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
