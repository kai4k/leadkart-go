// error_handling_arch_test.go — Principle M: Error handling discipline.
//
// Cheney + Go 1.13 errors package: sentinel errors, no magic-string matching,
// no panic(string), wrap with %w, custom error types implement Is(),
// domain errors use debug-tier text (HTTP layer maps to wire).

package architecture_test

import (
	"go/ast"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestArch_SentinelErrorsNamedErr asserts package-level errors.New() is
// assigned to a var ErrXxx.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_SentinelErrorsNamedErr(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_SentinelErrorsNamedErr", checkSentinelErrorsNamedErr)
}

func checkSentinelErrorsNamedErr(t *testing.T, root, ext string) []finding {
	t.Helper()
	// Package-level `[var ]x = errors.New(` must be named Err*/err*.
	pkgLvlNewRE := regexp.MustCompile(`(?m)^(?:var\s+)?(\w+)\s*=\s*errors\.New\(`)
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		for _, m := range pkgLvlNewRE.FindAllStringSubmatch(stripGoComments(string(src)), -1) {
			if name := m[1]; !strings.HasPrefix(name, "Err") && !strings.HasPrefix(name, "err") {
				out = append(out, finding{key: rel, msg: name + " = errors.New(...) not named Err*/err*"})
			}
		}
	})
	return out
}

// TestArch_NoErrorDotMessageInProduction asserts err.Error() is absent from
// app/ and adapters/ outside log/HTTP layers.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoErrorDotMessageInProduction(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoErrorDotMessageInProduction", checkNoErrorDotMessageInProduction)
}

func checkNoErrorDotMessageInProduction(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	internalRoot := filepath.Join(root, "internal")
	// Match `err.Error()` (or `e.Error()`, `xerr.Error()` etc.).
	errMethodRE := regexp.MustCompile(`\b\w*[Ee]rr\w*\.Error\(\s*\)`)

	for _, mod := range fxaModules(root) {
		for _, layer := range []string{"app", "adapters"} {
			dir := filepath.Join(internalRoot, mod, layer)
			fxaWalk(t, ext, dir, false, func(path string, src []byte) {
				slash := pathToSlash(path)
				if strings.Contains(slash, "/adapters/db/") {
					return
				}
				body := string(src)
				// Strip Error() method bodies so they don't self-flag.
				errMethodBodyRE := regexp.MustCompile(`(?s)func\s*\([^)]+\)\s+Error\(\)\s+string\s*\{[^}]*\}`)
				body = errMethodBodyRE.ReplaceAllString(body, "func errStripped() string { return \"\" }")
				lines := strings.Split(body, "\n")
				for i, ln := range lines {
					if !errMethodRE.MatchString(ln) {
						continue
					}
					if strings.Contains(ln, "slog.") || strings.Contains(ln, "log.") {
						continue
					}
					if strings.Contains(ln, "writeError") ||
						strings.Contains(ln, "writeProblem") ||
						strings.Contains(ln, "ErrorResponse{") {
						continue
					}
					out = append(out, finding{key: fxaKey(root, path), msg: slash + ":" + itoa(i+1)})
				}
			})
		}
	}
	return out
}

// TestArch_CustomErrorsImplementIs asserts error types wrapping a sentinel
// field also implement Is(). Opt out via arch-test:no-errors-is.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_CustomErrorsImplementIs(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_CustomErrorsImplementIs", checkCustomErrorsImplementIs)
}

func checkCustomErrorsImplementIs(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	internalRoot := filepath.Join(root, "internal")

	for _, mod := range fxaModules(root) {
		modDir := filepath.Join(internalRoot, mod)
		fxaWalk(t, ext, modDir, false, func(path string, src []byte) {
			_, file := parseFile(t, path, src)
			info := map[string]struct {
				hasError, hasIs, hasSentinel, optOut bool
			}{}
			for _, d := range file.Decls {
				gd, ok := d.(*ast.GenDecl)
				if ok {
					for _, sp := range gd.Specs {
						ts, ok := sp.(*ast.TypeSpec)
						if !ok {
							continue
						}
						st, ok := ts.Type.(*ast.StructType)
						if !ok {
							continue
						}
						rec := info[ts.Name.Name]
						for _, f := range st.Fields.List {
							if id, ok := f.Type.(*ast.Ident); ok && id.Name == "error" {
								for _, n := range f.Names {
									if strings.Contains(strings.ToLower(n.Name), "sentinel") ||
										strings.Contains(strings.ToLower(n.Name), "wrapped") ||
										n.Name == "Inner" {
										rec.hasSentinel = true
									}
								}
							}
						}
						info[ts.Name.Name] = rec
					}
				}
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Recv == nil || len(fd.Recv.List) == 0 {
					continue
				}
				recvType := exprString(fd.Recv.List[0].Type)
				recvType = strings.TrimPrefix(recvType, "*")
				rec := info[recvType]
				if fd.Name.Name == "Error" {
					rec.hasError = true
				}
				if fd.Name.Name == "Is" {
					rec.hasIs = true
				}
				info[recvType] = rec
			}
			// Check opt-out comments per-type via raw source scan.
			body := string(src)
			for name, rec := range info {
				if !rec.hasError || !rec.hasSentinel || rec.hasIs {
					continue
				}
				if strings.Contains(body, "type "+name+" ") &&
					strings.Contains(body, "arch-test:no-errors-is") {
					continue
				}
				out = append(out, finding{key: fxaKey(root, path), msg: pathToSlash(path) + ": " + name})
			}
		})
	}
	return out
}

// TestArch_NoPanicString asserts panic("...") is absent. Use panic(fmt.Errorf(...))
// or return an error.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoPanicString(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoPanicString", checkNoPanicString)
}

func checkNoPanicString(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		lines := strings.Split(string(src), "\n")
		for i, ln := range lines {
			if !strings.HasPrefix(strings.TrimSpace(ln), "panic(\"") {
				continue
			}
			// Allow the canonical guard pattern: panic right after a nil/zero check.
			isGuard := false
			for j := i - 1; j >= 0 && j > i-4; j-- {
				p := strings.TrimSpace(lines[j])
				if strings.HasPrefix(p, "if ") &&
					(strings.Contains(p, "== nil") || strings.Contains(p, `== ""`) ||
						strings.Contains(p, "<") || strings.Contains(p, "len(") ||
						strings.Contains(p, "!") || strings.Contains(p, ".Valid()") ||
						strings.Contains(p, ".IsZero()") || strings.Contains(p, ".Empty()")) {
					isGuard = true
					break
				}
			}
			if !isGuard {
				out = append(out, finding{key: rel, msg: "line " + itoa(i+1) + ": panic(\"...\") loses the structured chain; use panic(fmt.Errorf(...)) or return"})
			}
		}
	})
	return out
}

// TestArch_NoMessageStringMatching asserts strings.Contains(err.Error(), ...)
// is absent. Use errors.Is + typed sentinel.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoMessageStringMatching(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoMessageStringMatching", checkNoMessageStringMatching)
}

func checkNoMessageStringMatching(t *testing.T, root, ext string) []finding {
	t.Helper()
	matchRE := regexp.MustCompile(`strings\.Contains\(\s*\w*[Ee]rr\w*\.Error\(\)`)
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if matchRE.MatchString(stripGoComments(string(src))) {
			out = append(out, finding{key: rel, msg: "strings.Contains(err.Error(), ...); use errors.Is + typed sentinel"})
		}
	})
	return out
}

// TestArch_ErrorsAsOverTypeAssertion asserts raw err.(*T) type-assertions are
// absent. Use errors.As (wrap-safe).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_ErrorsAsOverTypeAssertion(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_ErrorsAsOverTypeAssertion", checkErrorsAsOverTypeAssertion)
}

func checkErrorsAsOverTypeAssertion(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	internalRoot := filepath.Join(root, "internal")
	// Raw assert on an err-named symbol: `err.(*FooErr)` outside
	// type-switch context.
	assertRE := regexp.MustCompile(`\b\w*[Ee]rr\w*\.\(\*?\w+(?:\.\w+)?\)`)

	fxaWalk(t, ext, internalRoot, false, func(path string, src []byte) {
		body := stripGoComments(string(src))
		// Strip type-switch blocks (`err.(type)`).
		body = regexp.MustCompile(`\b\w*[Ee]rr\w*\.\(type\)`).ReplaceAllString(body, "")
		if assertRE.MatchString(body) {
			out = append(out, finding{key: fxaKey(root, path), msg: pathToSlash(path)})
		}
	})
	return out
}

// TestArch_PackageExportsErrSentinels asserts every domain aggregate package
// exports at least one ErrXxx sentinel.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_PackageExportsErrSentinels(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_PackageExportsErrSentinels", checkPackageExportsErrSentinels)
}

func checkPackageExportsErrSentinels(t *testing.T, root, ext string) []finding {
	t.Helper()
	pureVO := map[string]bool{
		"errs": true, "ids": true, "slug": true, "email": true,
		"phone": true, "pan": true, "gst": true, "postaladdress": true,
		"druglicence": true, "pagination": true, "tenancy": true,
	}
	sentinelRE := regexp.MustCompile(`(?m)^(?:var\s+)?Err\w+\s*=`)
	hasErr := map[string]bool{} // "<mod>/domain/<pkg>" -> has an Err* sentinel
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		if !ok || mod == "common" || mod == "architecture" {
			return
		}
		tail, found := strings.CutPrefix(rest, "domain/")
		pkg, _, nested := strings.Cut(tail, "/")
		if !found || !nested || pureVO[pkg] {
			return
		}
		k := mod + "/domain/" + pkg
		hasErr[k] = hasErr[k] || sentinelRE.MatchString(stripGoComments(string(src)))
	})
	var out []finding
	for k, ok := range hasErr {
		if !ok {
			out = append(out, finding{key: "internal/" + k, msg: "domain aggregate package exports no Err* sentinel (handlers can't map errors)"})
		}
	}
	return out
}

// TestArch_DomainErrorsNoUserStrings asserts domain Err sentinel messages don't
// look user-facing (sentence-case with period, or "Please ...").
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_DomainErrorsNoUserStrings(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_DomainErrorsNoUserStrings", checkDomainErrorsNoUserStrings)
}

func checkDomainErrorsNoUserStrings(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	internalRoot := filepath.Join(root, "internal")
	// Match `Err... = errors.New("...")`.
	errLitRE := regexp.MustCompile(`Err\w+\s*=\s*errors\.New\("([^"]+)"`)

	for _, mod := range fxaModules(root) {
		domainDir := filepath.Join(internalRoot, mod, "domain")
		fxaWalk(t, ext, domainDir, false, func(path string, src []byte) {
			body := stripGoComments(string(src))
			for _, m := range errLitRE.FindAllStringSubmatch(body, -1) {
				msg := m[1]
				// User-string heuristic: starts with capital + has
				// spaces + ends with period OR contains "Please".
				if strings.Contains(msg, "Please ") {
					out = append(out, finding{key: fxaKey(root, path), msg: pathToSlash(path) + ": " + truncate(msg, 50)})
					continue
				}
				if len(msg) > 0 && msg[0] >= 'A' && msg[0] <= 'Z' &&
					strings.Contains(msg, " ") &&
					strings.HasSuffix(msg, ".") {
					out = append(out, finding{key: fxaKey(root, path), msg: pathToSlash(path) + ": " + truncate(msg, 50)})
				}
			}
		})
	}
	return out
}
