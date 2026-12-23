// auth_middleware_arch_test.go — Principle 7: Auth in Middleware.
//
// ADR 0007/0011/0031/0036 + OWASP A01:2023: every route is public (allow-listed)
// or gated by a canonical middleware. No ad-hoc auth checks in handler bodies.

package architecture_test

import (
	"fmt"
	"go/ast"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// publicAPIRoutes reads the unauthenticated API routes from the contract itself: an operation that
// declares `security: []` in api/openapi.yaml is public (login, refresh, logout, the sign-in steps, a
// shared document whose token is the credential). Anything else under /api/ must carry an auth gate.
// Routes outside /api/ (root redirect, favicon, docs, the spec file) are the host's own surface, not the
// product API, and are not examined.
func publicAPIRoutes(t *testing.T) map[string]bool {
	t.Helper()
	return publicAPIRoutesIn(loadSpec(t))
}

func publicAPIRoutesIn(doc map[string]any) map[string]bool {
	out := map[string]bool{}
	paths, _ := doc["paths"].(map[string]any)
	for path, raw := range paths {
		methods, _ := raw.(map[string]any)
		for method, opRaw := range methods {
			op, _ := opRaw.(map[string]any)
			if sec, ok := op["security"].([]any); ok && len(sec) == 0 {
				out[strings.ToUpper(method)+" "+path] = true
			}
		}
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 43: TestArch_EveryAuthenticatedRouteHasMiddleware
// ----------------------------------------------------------------------------
//
// Every registration the shared scanner reads (route_scan_test.go) is either in
// publicRoutesAllowList or carries an auth gate (RequireAuth / RequireFreshStamp
// / a permission gate / RequirePlatform...), recognised as identifiers in call
// position, never as words in the source.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_EveryAuthenticatedRouteHasMiddleware(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryAuthenticatedRouteHasMiddleware", checkEveryAuthenticatedRouteHasMiddleware)
}

func checkEveryAuthenticatedRouteHasMiddleware(t *testing.T, root, ext string) []finding {
	t.Helper()
	routes, offences := fxaRoutes(t, root, ext)
	failOnOffences(t, offences)
	if len(routes) == 0 {
		t.Fatal("scanner found no routes")
	}
	var out []finding
	public := publicAPIRoutesIn(fxaSpec(t, root, ext))
	registered := map[string]routeReg{}
	for _, reg := range routes {
		registered[reg.Pattern] = reg
		_, path, _ := strings.Cut(reg.Pattern, " ")
		if !strings.HasPrefix(path, "/api/") {
			continue
		}
		key := reg.File + ":" + reg.Pattern
		if public[reg.Pattern] {
			if reg.firstGate() >= 0 {
				out = append(out, finding{key, fmt.Sprintf("%s:%d â€” %s declares `security: []` in the OpenAPI spec but carries an auth gate", reg.File, reg.Line, reg.Pattern)})
			}
			continue
		}
		if reg.firstGate() < 0 {
			out = append(out, finding{key, fmt.Sprintf("%s:%d â€” %s lacks an authn.Require* gate (add the gate, or declare `security: []` on the operation in api/openapi.yaml if it is intentionally unauthenticated)", reg.File, reg.Line, reg.Pattern)})
		}
	}
	for key := range public {
		if _, ok := registered[key]; !ok {
			out = append(out, finding{"openapi:" + key, fmt.Sprintf("OpenAPI operation %q declares `security: []` but no route is registered for it", key)})
		}
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 44: TestArch_PermissionConstantsFromCatalog
// ----------------------------------------------------------------------------
//
// Every call to RequirePermission / RequireAnyPermission passes an
// identifier from `permission.IdentityPermissions.*`, NOT a string
// literal. Per ADR 0036: permissions are a closed set. A string literal
// in a call site bypasses the catalogue + breaks IDE refactors when
// a permission is renamed.
//
// Detection: parse every ports/*.go; find CallExprs to `RequirePermission`
// or `RequireAnyPermission` (selector-suffix match); inspect argument
// types — flag `*ast.BasicLit` (string literal).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_PermissionConstantsFromCatalog(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_PermissionConstantsFromCatalog", checkPermissionConstantsFromCatalog)
}

func checkPermissionConstantsFromCatalog(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if mod, rest, ok := internalModuleOf(goModule + rel); !ok || mod == "common" || mod == "architecture" || !under(rest, "ports") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := callName(call.Fun)
			if name != "RequirePermission" && name != "RequireAnyPermission" {
				return true
			}
			for _, arg := range call.Args {
				if lit, ok := arg.(*ast.BasicLit); ok {
					out = append(out, finding{key: rel + ":" + name, msg: name + " called with string literal " + lit.Value + "; use a constant from the permission catalogue"})
				}
			}
			return true
		})
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 45: TestArch_MiddlewareOrderCanonical
// ----------------------------------------------------------------------------
//
// The canonical chain order in httpmw.PublicChain MUST be:
//
//	Correlation → RequestLog → Recover → IPRateLimit → Idempotency
//
// (then per-route auth + handler).
//
// Detection: parse internal/common/httpmw/chain.go; locate the
// `PublicChain` function; assert the return body lists these names
// in this order.
func TestArch_MiddlewareOrderCanonical(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_MiddlewareOrderCanonical", checkMiddlewareOrderCanonical)
}

func checkMiddlewareOrderCanonical(t *testing.T, root, ext string) []finding {
	t.Helper()
	canonical := []string{"Correlation", "RequestLog", "Recover", "ipLimiter", "Middleware"}

	chainPath := filepath.Join(root, "internal", "common", "httpmw", "chain"+ext)
	raw, err := readFileBytes(chainPath)
	if err != nil {
		t.Fatalf("read %s: %v", chainPath, err)
	}
	text := string(raw)
	start := strings.Index(text, "func PublicChain(")
	if start < 0 {
		t.Fatal("could not locate PublicChain in chain.go")
	}
	end := start + 2000
	if end > len(text) {
		end = len(text)
	}
	body := text[start:end]

	var out []finding
	pos := 0
	for _, marker := range canonical {
		next := strings.Index(body[pos:], marker)
		if next < 0 {
			out = append(out, finding{"internal/common/httpmw/chain.go:" + marker, fmt.Sprintf("PublicChain body missing marker %q at or after offset %d", marker, pos)})
			continue
		}
		pos += next + len(marker)
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 46: TestArch_IdempotencyOnMutationEndpoints
// ----------------------------------------------------------------------------
//
// Every operation in api/openapi.yaml with HTTP method POST / PUT /
// PATCH declares the `X-Command-Id` header parameter (per ADR 0031).
// Stripe canon: write endpoints accept idempotency keys; replay returns
// the original response without re-executing.
func TestArch_IdempotencyOnMutationEndpoints(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_IdempotencyOnMutationEndpoints", checkIdempotencyOnMutationEndpoints)
}

func checkIdempotencyOnMutationEndpoints(t *testing.T, root, ext string) []finding {
	t.Helper()
	doc := fxaSpec(t, root, ext)
	paths, _ := doc["paths"].(map[string]any)
	if paths == nil {
		t.Fatal("openapi.yaml has no paths object")
	}

	exempt := map[string]bool{}

	var out []finding
	for pathKey, raw := range paths {
		methods, _ := raw.(map[string]any)
		for method, opRaw := range methods {
			method = strings.ToUpper(method)
			if method != "POST" && method != "PUT" && method != "PATCH" {
				continue
			}
			key := method + " " + pathKey
			if exempt[key] || strings.HasPrefix(pathKey, "/api/v1/auth/") {
				continue
			}
			op, _ := opRaw.(map[string]any)
			params, _ := op["parameters"].([]any)
			hasXCmdID := false
			for _, p := range params {
				pm, _ := p.(map[string]any)
				if name, _ := pm["name"].(string); strings.EqualFold(name, "X-Command-Id") {
					hasXCmdID = true
					break
				}
				if ref, _ := pm["$ref"].(string); strings.HasSuffix(ref, "/parameters/XCommandId") {
					hasXCmdID = true
					break
				}
			}
			if !hasXCmdID {
				out = append(out, finding{key, "openapi.yaml: POST/PUT/PATCH op missing X-Command-Id parameter â€” add `parameters: [{$ref: '#/components/parameters/XCommandId'}]` (Stripe canon + ADR 0031)"})
			}
		}
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 47: TestArch_PasswordFieldsTyped
// ----------------------------------------------------------------------------
//
// Fields named `Password` / `password` have type `string` only inside
// command-input DTOs (`*Command` / `*Request` / `*Input` suffix);
// never on response DTOs (which can be logged + serialised).
//
// Detection: walk every struct with a Password field of type string;
// assert struct name matches one of the input suffixes OR is on a
// documented allow-list.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_PasswordFieldsTyped(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_PasswordFieldsTyped", checkPasswordFieldsTyped)
}

func checkPasswordFieldsTyped(t *testing.T, root, ext string) []finding {
	t.Helper()

	inputSuffixes := []string{"Command", "Request", "Input", "Cmd", "Body", "Payload"}
	// arch-relaxation: TestArch_PasswordFieldsTyped | Domain value objects, config structs and the one-time temporary-password responses that legitimately carry a string password (ADR 0078, ADR 0079: no-store, never logged).
	allowedExactTypes := map[string]bool{
		"PasswordSettings":     true, // domain VO — string is part of the type definition
		"PasswordRequirements": true,
		"RedisConfig":          true, // config struct sources Redis password from koanf-loaded env
		// ADR 0078: the admin reset's one-time temporary password IS the response (201, Cache-Control:
		// no-store, never logged or stored in clear: only its Argon2id hash is persisted).
		"TemporaryPasswordResponse": true,
		// ADR 0079: a bulk activation answers each activated person's one-time temporary password,
		// on the same terms (200, Cache-Control: no-store, idempotency-ineligible, never logged or
		// stored in clear): the command's result row and its wire row.
		"ActivatedUser":    true,
		"ActivatedUserDto": true,
		// ADR 0079: a reactivation answers the one-time temporary password of a person Active in
		// no other company, on the same terms (201, Cache-Control: no-store, never logged or stored
		// in clear): the command's result and its wire answer.
		"ReactivateUserResult":   true,
		"ReactivateUserResponse": true,
	}

	var out []finding

	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				return true
			}
			if allowedExactTypes[ts.Name.Name] {
				return true
			}
			for _, field := range st.Fields.List {
				id, ok := field.Type.(*ast.Ident)
				if !ok || id.Name != "string" {
					continue
				}
				for _, fn := range field.Names {
					low := strings.ToLower(fn.Name)
					if !strings.Contains(low, "password") {
						continue
					}
					// Skip if obviously a hash (PasswordHash etc.).
					if strings.Contains(low, "hash") {
						continue
					}
					ok := false
					for _, suf := range inputSuffixes {
						if strings.HasSuffix(ts.Name.Name, suf) {
							ok = true
							break
						}
					}
					if !ok {
						out = append(out, finding{key: rel + ":" + ts.Name.Name + "." + fn.Name, msg: "a plain-text password string on a non-input struct; keep it to command-input DTOs"})
					}
				}
			}
			return true
		})
	})

	return out
}

// ============================================================================
// Principle D deep — JWT / auth / crypto hardening (7 tests added per the
// comprehensive catalog brief). ADR 0011 + ADR 0012 + security.md.
// ============================================================================

// ----------------------------------------------------------------------------
// D1: TestArch_AccessTokenTTLBounded
// ----------------------------------------------------------------------------
//
// security.md: access tokens are short-lived (≤ 30min). Longer windows
// turn a single replay into a long-running compromise. Per OAuth 2.1
// + Auth0 best practices canon.
func TestArch_AccessTokenTTLBounded(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_AccessTokenTTLBounded", checkAccessTokenTTLBounded)
}

func checkAccessTokenTTLBounded(t *testing.T, root, ext string) []finding {
	t.Helper()
	const key = "internal/identity/app/jwt/jwt.go"
	path := filepath.Join(root, "internal", "identity", "app", "jwt", "jwt"+ext)
	src, err := readFileBytes(path)
	if err != nil {
		t.Fatalf("read jwt.go: %v", err)
	}
	body := string(src)

	re := regexp.MustCompile(`AccessTokenTTL\s*=\s*([\d]+)\s*\*\s*time\.(Minute|Hour|Second)`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		return []finding{{key, "AccessTokenTTL constant not declared in canonical `N * time.Unit` form"}}
	}
	n := atoi(m[1])
	var minutes int
	switch m[2] {
	case "Second":
		minutes = n / 60
	case "Minute":
		minutes = n
	case "Hour":
		minutes = n * 60
	}
	if minutes > 30 {
		return []finding{{key, fmt.Sprintf("AccessTokenTTL = %d minutes (cap 30; OAuth 2.1 + Auth0 best-practice)", minutes)}}
	}
	return nil
}

// ----------------------------------------------------------------------------
// D2: TestArch_RefreshTokenTTLBounded
// ----------------------------------------------------------------------------
//
// Refresh-token absolute-expiry MUST be ≤ 14d. Per security.md "rotation
// + absolute lifetime"; longer-living refresh tokens become bearer-key
// equivalents.
//
// LeadKart stores refresh TTL as a config-injected duration (not a
// constant). Walk every config-default site + the integration-test
// constant declarations and bound them.
func TestArch_RefreshTokenTTLBounded(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_RefreshTokenTTLBounded", checkRefreshTokenTTLBounded)
}

func checkRefreshTokenTTLBounded(t *testing.T, root, ext string) []finding {
	t.Helper()
	maxMinutes := 14 * 24 * 60 // 14 days

	re := regexp.MustCompile(`(?i)refresh\w*TTL\s*=\s*([\d]+)\s*\*\s*([\d]+)?\s*\*?\s*time\.(Hour|Minute|Second)`)

	var out []finding
	walkSources(t, root, "internal/identity", ext, true, func(rel string, src []byte) {
		for _, m := range re.FindAllStringSubmatch(string(src), -1) {
			n := atoi(m[1])
			mult := 1
			if m[2] != "" {
				mult = atoi(m[2])
			}
			var minutes int
			switch m[3] {
			case "Second":
				minutes = (n * mult) / 60
			case "Minute":
				minutes = n * mult
			case "Hour":
				minutes = n * mult * 60
			}
			if minutes > maxMinutes {
				out = append(out, finding{key: rel, msg: "refresh-token TTL exceeds 14d (security.md): " + m[0]})
			}
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// D3: TestArch_JWTSigningMethodHS256OrRS256
// ----------------------------------------------------------------------------
//
// Only HS256 (HMAC) or RS256 (RSA) signing methods allowed. ES256
// (ECDSA) is acceptable in principle but unused here. `none` (no
// signing) is a known JWT-library CVE class — explicitly banned.
//
// Predicate: every `jwtv5.SigningMethod*` reference must be one of
// the allowed methods.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_JWTSigningMethodHS256OrRS256(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_JWTSigningMethodHS256OrRS256", checkJWTSigningMethodHS256OrRS256)
}

func checkJWTSigningMethodHS256OrRS256(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	allowed := map[string]bool{
		"SigningMethodHS256": true,
		"SigningMethodHS384": true,
		"SigningMethodHS512": true,
		"SigningMethodRS256": true,
		"SigningMethodRS384": true,
		"SigningMethodRS512": true,
	}

	re := regexp.MustCompile(`SigningMethod\w+`)
	internalRoot := filepath.Join(root, "internal")

	fxaWalk(t, ext, internalRoot, false, func(path string, src []byte) {
		body := stripGoComments(string(src))
		for _, m := range re.FindAllString(body, -1) {
			if m == "SigningMethod" {
				continue
			}
			if !allowed[m] {
				out = append(out, finding{key: fxaKey(root, path), msg: pathToSlash(path) + ": " + m})
			}
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// D4: TestArch_JWTKidHeaderRequired
// ----------------------------------------------------------------------------
//
// Multi-key rotation needs the `kid` header. Every Issue path must
// set it; every Verify path must read it. Drift here breaks
// rotation-on-rollover (the new key is rejected because verifiers
// can't route to it).
func TestArch_JWTKidHeaderRequired(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_JWTKidHeaderRequired", checkJWTKidHeaderRequired)
}

func checkJWTKidHeaderRequired(t *testing.T, root, ext string) []finding {
	t.Helper()
	const key = "internal/identity/app/jwt/jwt.go"
	path := filepath.Join(root, "internal", "identity", "app", "jwt", "jwt"+ext)
	src, err := readFileBytes(path)
	if err != nil {
		t.Fatalf("read jwt.go: %v", err)
	}
	body := string(src)
	var out []finding
	if !strings.Contains(body, `Header["kid"]`) {
		out = append(out, finding{key + ":issue", `jwt.go does not set Header["kid"] on issued tokens (rotation breaks)`})
	}
	if !strings.Contains(body, `t.Header["kid"]`) {
		out = append(out, finding{key + ":verify", `jwt.go does not read Header["kid"] on Verify (no key-routing)`})
	}
	return out
}

// ----------------------------------------------------------------------------
// D5: TestArch_NoBcryptOrScrypt
// ----------------------------------------------------------------------------
//
// ADR 0012 locks Argon2id. Bcrypt + Scrypt imports are banned to
// prevent accidental "I prefer the API" backsliding. The PHC string
// format is the only acceptable hash format in the codebase.
func TestArch_NoBcryptOrScrypt(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoBcryptOrScrypt", checkNoBcryptOrScrypt)
}

func checkNoBcryptOrScrypt(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	internalRoot := filepath.Join(root, "internal")

	fxaWalk(t, ext, internalRoot, true, func(path string, src []byte) {
		for _, im := range parseImports(t, path, src) {
			if strings.HasSuffix(im, "/bcrypt") || strings.HasSuffix(im, "/scrypt") {
				// Allow tests that explicitly assert non-use.
				if strings.HasSuffix(path, "_test.go") &&
					strings.Contains(string(src), "// arch-test:asserts-non-use") {
					continue
				}
				out = append(out, finding{key: fxaKey(root, path), msg: pathToSlash(path) + ": imports " + im})
			}
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// D6: TestArch_Argon2ParamsMeetOWASP
// ----------------------------------------------------------------------------
//
// OWASP Password Storage Cheat Sheet 2025: Argon2id minimum is
// memory ≥ 19 MiB (19456 KiB), iterations ≥ 2, parallelism ≥ 1.
// (RFC 9106 §4 also acceptable: m=12MiB, t=3, p=1.) We enforce the
// stricter Memory-first OWASP profile because LeadKart is bcrypt-
// replacement, not constrained-hardware.
func TestArch_Argon2ParamsMeetOWASP(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_Argon2ParamsMeetOWASP", checkArgon2ParamsMeetOWASP)
}

func checkArgon2ParamsMeetOWASP(t *testing.T, root, ext string) []finding {
	t.Helper()
	const key = "internal/identity/app/argon2/argon2.go"
	path := filepath.Join(root, "internal", "identity", "app", "argon2", "argon2"+ext)
	src, err := readFileBytes(path)
	if err != nil {
		t.Fatalf("read argon2.go: %v", err)
	}
	body := string(src)

	memRE := regexp.MustCompile(`Memory\s+uint32\s*=\s*(\d+)(?:\s*\*\s*(\d+))?`)
	iterRE := regexp.MustCompile(`Iterations\s+uint32\s*=\s*(\d+)`)
	parRE := regexp.MustCompile(`Parallel\s+uint8\s*=\s*(\d+)`)

	memM := memRE.FindStringSubmatch(body)
	iterM := iterRE.FindStringSubmatch(body)
	parM := parRE.FindStringSubmatch(body)
	if memM == nil || iterM == nil || parM == nil {
		return []finding{{key, "argon2.go missing canonical Memory/Iterations/Parallel constants"}}
	}

	mem := atoi(memM[1])
	if memM[2] != "" {
		mem *= atoi(memM[2])
	}
	iter := atoi(iterM[1])
	par := atoi(parM[1])

	var out []finding
	if mem < 19*1024 {
		out = append(out, finding{key + ":Memory", fmt.Sprintf("Argon2 Memory = %d KiB; OWASP 2025 floor 19456 KiB (19 MiB)", mem)})
	}
	if iter < 2 {
		out = append(out, finding{key + ":Iterations", fmt.Sprintf("Argon2 Iterations = %d; OWASP 2025 floor 2", iter)})
	}
	if par < 1 {
		out = append(out, finding{key + ":Parallel", fmt.Sprintf("Argon2 Parallel = %d; minimum 1", par)})
	}
	return out
}

// ----------------------------------------------------------------------------
// D7: TestArch_NoCryptoMd5OrSha1ForSecurity
// ----------------------------------------------------------------------------
//
// MD5 + SHA-1 are cryptographically broken (collision attacks
// practical since 2017 — Stevens et al). Banned in security
// contexts; allowed only with an explicit arch-test marker
// (e.g. ETag / cache-key hashing where collisions don't matter).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoCryptoMd5OrSha1ForSecurity(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoCryptoMd5OrSha1ForSecurity", checkNoCryptoMd5OrSha1ForSecurity)
}

func checkNoCryptoMd5OrSha1ForSecurity(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	internalRoot := filepath.Join(root, "internal")

	fxaWalk(t, ext, internalRoot, false, func(path string, src []byte) {
		for _, im := range parseImports(t, path, src) {
			if im != "crypto/md5" && im != "crypto/sha1" {
				continue
			}
			if strings.Contains(string(src), "arch-test:non-security-hash") {
				continue
			}
			out = append(out, finding{key: fxaKey(root, path), msg: pathToSlash(path) + ": imports " + im})
		}
	})
	return out
}

// helper: simple base-10 string->int (avoids strconv import where one symbol is needed).
func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return n
		}
		n = n*10 + int(c-'0')
	}
	return n
}
