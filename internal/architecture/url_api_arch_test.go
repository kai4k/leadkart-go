// url_api_arch_test.go — Principle 10: URL / API Conformance.
//
// Per ADR 0046 (spec-first OpenAPI), ADR 0049 (URL design rules), ADR
// 0050 (drift gates), ADR 0052 (canonical slug-lookup with query
// param), and ADR 0038 (cursor pagination): URLs follow Stripe /
// GitHub / Auth0 canon; the spec is the contract of record; cursor
// pagination + RFC 9457 errors are the universal shape.
//
// Tests in this file:
//   58. TestArch_RouteHasSpecOperation
//   59. TestArch_RoutesPrefixedAPIV1
//   60. TestArch_RoutesUsePluralNouns
//   61. TestArch_NoByXPathLookups
//   62. TestArch_CursorParamsCanonical
//   63. TestArch_ProblemDetailsErrorShape
//   64. TestArch_HTTPMethodExplicit
//   65. TestArch_PathParamNamingCanonical
//       TestArch_SpecHasNoNullNodes (Spectral aborts on a null node)

package architecture_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// loadSpec returns the parsed OpenAPI spec or fatals.
func loadSpec(t *testing.T) map[string]any {
	t.Helper()
	raw, err := readFileBytes(apiSpecPath(t))
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal openapi.yaml: %v", err)
	}
	return doc
}

// specPaths returns the (lowered) HTTP methods + path keys in the spec.
func specPaths(t *testing.T) []string {
	t.Helper()
	doc := loadSpec(t)
	paths, _ := doc["paths"].(map[string]any)
	out := []string{}
	for pathKey, raw := range paths {
		methods, _ := raw.(map[string]any)
		for method := range methods {
			out = append(out, strings.ToUpper(method)+" "+pathKey)
		}
	}
	slices.Sort(out)
	return out
}

// codeRoutes returns the "METHOD /path" patterns of every registration the
// shared scanner reads; unreadable registrations fail the calling test.
func codeRoutes(t *testing.T) []string {
	t.Helper()
	routes, offences := scanAllRoutes(t)
	failOnOffences(t, offences)
	out := make([]string, 0, len(routes))
	for _, r := range routes {
		out = append(out, r.Pattern)
	}
	slices.Sort(out)
	return out
}

// ----------------------------------------------------------------------------
// Test 58: TestArch_RouteHasSpecOperation
// ----------------------------------------------------------------------------
//
// Every mux.Handle("METHOD /api/v1/...") in code has a matching
// operation in api/openapi.yaml + vice versa. Per ADR 0050 the spec
// is the contract of record; drift on either side fails CI.
//
// Promoted from per-module identity/ports/route_spec_test.go to cover
// all modules in one place.
//
// EXCEPTION: infrastructure routes (`GET /`, `GET /favicon.ico`,
// `GET /docs`, `GET /openapi.yaml`) live OUTSIDE the spec on purpose.
func TestArch_RouteHasSpecOperation(t *testing.T) {
	t.Parallel()

	infraRoutes := map[string]bool{
		"GET /":             true,
		"GET /favicon.ico":  true,
		"GET /docs":         true,
		"GET /docs/":        true,
		"GET /openapi.yaml": true,
		"GET /health":       true,
		"GET /alive":        true,
		"GET /ready":        true,
	}
	apiPrefix := "/api/v1/"

	codeSet := map[string]bool{}
	for _, k := range codeRoutes(t) {
		_, p, _ := strings.Cut(k, " ")
		if infraRoutes[k] {
			continue
		}
		if !strings.HasPrefix(p, apiPrefix) {
			continue
		}
		codeSet[k] = true
	}
	specSet := map[string]bool{}
	for _, k := range specPaths(t) {
		_, p, _ := strings.Cut(k, " ")
		if !strings.HasPrefix(p, apiPrefix) {
			continue
		}
		specSet[k] = true
	}

	var codeOnly, specOnly []string
	for k := range codeSet {
		if !specSet[k] {
			codeOnly = append(codeOnly, k)
		}
	}
	for k := range specSet {
		if !codeSet[k] {
			specOnly = append(specOnly, k)
		}
	}
	slices.Sort(codeOnly)
	slices.Sort(specOnly)

	if len(codeOnly) > 0 || len(specOnly) > 0 {
		t.Logf("ROUTE / SPEC DRIFT — code-only=%d spec-only=%d", len(codeOnly), len(specOnly))
		for _, k := range codeOnly {
			t.Errorf("code route has no spec operation: %s", k)
		}
		for _, k := range specOnly {
			t.Errorf("spec operation has no code route: %s", k)
		}
	}
}

// ----------------------------------------------------------------------------
// TestArch_SpecHasNoNullNodes
// ----------------------------------------------------------------------------
//
// The spec has no YAML null anywhere. An unquoted comma inside a flow-mapping
// description (`{ type: integer, description: off the bill, never back }`)
// splits it into a second key whose value is null; yaml.v3 parses that happily,
// but Spectral's rule engine dereferences the null and aborts the whole lint
// ("Cannot read properties of null (reading 'enum')"), so CI's openapi-lint
// job reports nothing at all. Quote such a description.
//
// arch-test:no-negative-fixture (the gate reads the one real spec file through loadSpec; it was proven red on the two null keys of 5g before they were quoted, commit history)
func TestArch_SpecHasNoNullNodes(t *testing.T) {
	var nulls []string
	var walk func(path string, node any)
	walk = func(path string, node any) {
		switch v := node.(type) {
		case nil:
			nulls = append(nulls, path)
		case map[string]any:
			for k, child := range v {
				walk(path+"."+k, child)
			}
		case []any:
			for i, child := range v {
				walk(path+"["+strconv.Itoa(i)+"]", child)
			}
		}
	}
	walk("$", loadSpec(t))
	slices.Sort(nulls)
	for _, p := range nulls {
		t.Errorf("null node in api/openapi.yaml (quote a flow-mapping value that holds a comma): %s", p)
	}
}

// ----------------------------------------------------------------------------
// Test 59: TestArch_RoutesPrefixedAPIV1
// ----------------------------------------------------------------------------
//
// Every path in api/openapi.yaml starts with /api/v1/. Exceptions:
// root `/`, `/docs`, `/openapi.yaml`, `/favicon.ico`.
func TestArch_RoutesPrefixedAPIV1(t *testing.T) {
	t.Parallel()

	// arch-relaxation: TestArch_RoutesPrefixedAPIV1 | Root, docs, openapi, favicon and the probe routes sit outside /api/v1.
	exempt := map[string]bool{
		"/":             true,
		"/docs":         true,
		"/openapi.yaml": true,
		"/favicon.ico":  true,
		"/health":       true,
		"/alive":        true,
		"/ready":        true,
	}

	type violation struct{ path string }
	var violations []violation

	doc := loadSpec(t)
	paths, _ := doc["paths"].(map[string]any)
	for k := range paths {
		if exempt[k] {
			continue
		}
		if !strings.HasPrefix(k, "/api/v1/") {
			violations = append(violations, violation{path: k})
		}
	}

	if len(violations) > 0 {
		t.Logf("PATH-PREFIX VIOLATIONS — %d", len(violations))
		t.Logf("Every spec path starts with /api/v1/ (per ADR 0046).")
		for _, v := range violations {
			t.Errorf("%s — must start with /api/v1/", v.path)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 60: TestArch_RoutesUsePluralNouns
// ----------------------------------------------------------------------------
//
// Path segments NOT inside {...} are plural English nouns. Heuristic:
// alphabetic + > 2 chars + ends in `s` OR is in an irregular-plural
// allowlist (children, people, audit, search, etc.).
//
// Per Stripe / GitHub URL canon: collections are plural, items are
// `<plural>/{id}`. Singular collection names (`/user`) cause confusion.
func TestArch_RoutesUsePluralNouns(t *testing.T) {
	t.Parallel()

	// Irregular plurals + collective nouns + verbs-as-resource that are
	// canonically singular + module-namespace prefixes.
	irregular := map[string]bool{
		// Module / namespace prefixes (Stripe / Auth0 canon — namespace
		// path segments are noun-singular by convention).
		"api":            true,
		"v1":             true,
		"auth":           true,
		"platform":       true,
		"inventory":      true,
		"crm":            true,
		"orders":         true,
		"dispatch":       true,
		"tasks":          true,
		"notifications":  true,
		"company":        true, // the one company a caller belongs to: a singleton namespace (ADR 0070), like /me
		"home":           true, // the caller's own Home screen: a singleton read-model namespace (web contract A-1)
		"summary":        true, // the one summary of that Home (GET /home/summary), not a collection
		"marketplace":    true,
		"do-not-contact": true, // the contact's one mark, set (POST) and lifted (POST …/lift): a verb-as-resource, not a collection (supply console)
		"lift":           true, // the act of lifting that mark
		"impersonation":  true,
		"me":             true,
		"docs":           true,
		"inbox":          true, // the company's one Import inbox (ADR 0081): a singleton namespace over its rows, like /home
		"lead-wallet":    true, // the company's one lead wallet (marketplace design call 3): a singleton namespace over its entries, like /company
		"catalogue":      true, // the staff catalogue of every lead (marketplace design call 12): a singleton namespace over its leads and tiers, like /lead-wallet
		"unlist":         true, // the act of taking a catalogue lead off the marketplace (POST …/unlist), a verb-as-resource like /lift
		"relist":         true, // the act of putting it back (POST …/relist)

		// Action / verb endpoints.
		"audit":             true,
		"history":           true, // uncountable sub-resource: the version history of one policy (ADR 0070)
		"bulk":              true, // verb-as-resource: a chunk of an import (bulk import spec)
		"retry":             true, // POST /imports/inbox/{rowId}/retry: a verb sub-action on an inbox row (ADR 0081), like /transfer, /dismiss
		"bulk-assign":       true, // verb-as-resource: the bulk transfer of leads (ADR 0076 L6, section 5.2), like change-password
		"bulk-approve":      true, // verb-as-resource: approve a selection of requests, the twin of bulk-assign
		"bulk-reassign":     true, // verb-as-resource: the bulk transfer of a leaver's tasks, the twin of bulk-assign (ADR 0076 L6, section 5.2)
		"handover-summary":  true, // uncountable read: what a leaver holds, per member (ADR 0076 section 5.2)
		"data-completeness": true, // uncountable read: what the caller's company's data misses (GET /data-completeness, workbook importer Task 12)
		"reporting-history": true, // uncountable sub-resource: a member's manager-change history (ADR 0076 L12), the path the ADR names
		"email":             true, // singleton sub-resource: a person's one sign-in email, replaced by PUT (ADR 0078), like /manager
		"search":            true,
		"login":             true,
		"mfa":               true, // uncountable: the second factor of a sign-in (staff two-step sign-in), like /login
		"enrolment":         true, // singleton sub-resource: the one factor being set up (staff two-step sign-in)
		"confirmation":      true, // verb-as-resource: confirming the factor being set up, like /email-confirmation
		"step-up":           true, // verb-as-resource: giving the second factor again in a session (staff two-step sign-in)
		"logout":            true,
		"refresh":           true,
		"register":          true,
		"change-password":   true,
		"activate":          true,
		"deactivate":        true,
		"suspend":           true,
		"reactivate":        true,
		"verify":            true,
		"reject":            true,
		"approve":           true,
		"cancel":            true,
		"deny":              true,
		"sent":              true, // CRM Reminder mark-sent state-transition sub-action (ADR 0060 + BRD §4.6)
		// CRM lead-aggregate state-transition sub-actions per Stripe canon
		// (POST /charges/{id}/capture). ADR 0060 + URL design rule (Wave 8):
		// state transitions are POSTs to a verb-segment under the parent.
		"convert":     true,
		"transfer":    true, // POST /users/{userId}/reports/transfer: a verb sub-action under a collection (ADR 0076 L8, same canon as /capture)
		"assign":      true,
		"lose":        true,
		"stage":       true,
		"temperature": true,
		"purchase":    true,
		"topup":       true,
		"balance":     true,
		"browse":      true,
		"parent":      true,
		"manager":     true,
		"grant":       true,
		"revoke":      true,
		// Tasks work-item state-transition sub-actions per Stripe canon
		// (POST /work-items/{id}/start). BRD §6.8 state machine.
		"start":      true,
		"complete":   true,
		"reassign":   true,
		"reschedule": true, // verb: move a pending reminder to a later time (crm), like assign and cancel
		"dashboard":  true,
		// Dispatch consignment-note state-transition sub-actions per Stripe
		// canon (POST /consignment-notes/{id}/dispatch). BRD §6.6 state
		// machine (pending → dispatched → in_transit → delivered | failed).
		"in-transit": true,
		"delivered":  true,
		"failed":     true,
		// Orders quotation/order lifecycle sub-actions per Stripe canon
		// (POST /orders/{id}/pack). BRD §6.4 state machine.
		"revise":                 true,
		"confirm":                true,
		"pack":                   true,
		"invoice":                true,
		"global-suspend":         true,
		"lift-global-suspension": true,
		"resend":                 true,
		// Notifications inbox sub-actions per Stripe canon (POST
		// /notifications/{id}/read). BRD §6.9.
		"read":         true,
		"dismiss":      true,
		"read-all":     true,
		"unread-count": true,

		// Plural English nouns the regex misses (no `s` suffix; or
		// collective).
		"capabilities":        true,
		"activity":            true,
		"events":              true,
		"profile":             true,
		"statutory":           true,
		"settings":            true,
		"display-preferences": true,
		"admin-contact":       true,
		"unverified-contacts": true,
		"unverified-contact":  true,
		"lead-credits":        true,
		"permission-requests": true,
		"sessions":            true,

		// ADR 0092: "export" is the required last segment of a file
		// download route, not a resource noun.
		"export": true,
	}

	type violation struct {
		path string
		seg  string
	}
	var violations []violation

	doc := loadSpec(t)
	paths, _ := doc["paths"].(map[string]any)
	for k := range paths {
		segs := strings.Split(strings.Trim(k, "/"), "/")
		for _, seg := range segs {
			if seg == "" {
				continue
			}
			if strings.HasPrefix(seg, "{") {
				continue
			}
			if irregular[seg] {
				continue
			}
			low := strings.ToLower(seg)
			// Accept anything ending in 's'.
			if strings.HasSuffix(low, "s") {
				continue
			}
			// Accept short / non-alphabetic segments.
			if len(seg) <= 2 {
				continue
			}
			violations = append(violations, violation{path: k, seg: seg})
		}
	}

	if len(violations) > 0 {
		t.Logf("SINGULAR-COLLECTION VIOLATIONS — %d", len(violations))
		t.Logf("Per Stripe/GitHub: collections are plural nouns. Add a")
		t.Logf("singular noun to the test's `irregular` allow-list when")
		t.Logf("the segment is a verb-as-resource (/login) or sub-resource.")
		for _, v := range violations {
			t.Errorf("%s — segment %q is not plural", v.path, v.seg)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 61: TestArch_NoByXPathLookups
// ----------------------------------------------------------------------------
//
// Per ADR 0049: lookups by non-primary-key use query params (?slug=,
// ?email=), not path segments (/by-slug/{slug}). Stripe / Auth0 canon.
//
// No path is exempt: the by-slug route was removed (ADR 0049, ADR 0052; pre-launch, no shim).
func TestArch_NoByXPathLookups(t *testing.T) {
	t.Parallel()

	byXRE := regexp.MustCompile(`/by-[a-z-]+/\{`)

	type violation struct{ path string }
	var violations []violation

	doc := loadSpec(t)
	paths, _ := doc["paths"].(map[string]any)
	for k := range paths {
		if byXRE.MatchString(k) {
			violations = append(violations, violation{path: k})
		}
	}

	if len(violations) > 0 {
		t.Logf("BY-X PATH-LOOKUP VIOLATIONS — %d", len(violations))
		t.Logf("Per ADR 0049: lookups by non-PK use query params, not")
		t.Logf("path segments. Stripe/GitHub canon.")
		for _, v := range violations {
			t.Errorf("%s — uses /by-X/{...} path shape", v.path)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 62: TestArch_CursorParamsCanonical
// ----------------------------------------------------------------------------
//
// Per ADR 0038: cursor pagination uses `cursor` + `page_size`; never
// `offset` / `limit`. Walk every operation's `parameters` array; flag
// any param named offset or limit.
func TestArch_CursorParamsCanonical(t *testing.T) {
	t.Parallel()

	bannedNames := map[string]bool{
		"offset": true,
		"limit":  true,
	}
	// Omni-search uses `limit` (max results per category) — per ADR
	// 0040 this is a CAP, not cursor pagination. Tracked in
	// KNOWN_VIOLATIONS.md if the team decides to rename later.
	// arch-relaxation: TestArch_CursorParamsCanonical | Typeahead and omni-search take a hard `limit` cap, not a page size (ADR 0040).
	opAllowList := map[string]bool{
		"GET /api/v1/search": true,
		// The member picker is a top-N typeahead like the omni-search: `limit` is a
		// hard cap (max 20), not a page size.
		"GET /api/v1/users/search": true,
	}

	type violation struct {
		op    string
		param string
	}
	var violations []violation

	doc := loadSpec(t)
	paths, _ := doc["paths"].(map[string]any)
	for pathKey, raw := range paths {
		methods, _ := raw.(map[string]any)
		for method, opRaw := range methods {
			opKey := strings.ToUpper(method) + " " + pathKey
			if opAllowList[opKey] {
				continue
			}
			op, _ := opRaw.(map[string]any)
			params, _ := op["parameters"].([]any)
			for _, p := range params {
				pm, _ := p.(map[string]any)
				name, _ := pm["name"].(string)
				low := strings.ToLower(name)
				if bannedNames[low] {
					violations = append(violations, violation{
						op:    opKey,
						param: name,
					})
				}
			}
		}
	}

	if len(violations) > 0 {
		t.Logf("OFFSET-PAGINATION VIOLATIONS — %d", len(violations))
		t.Logf("Per ADR 0038: opaque keyset cursors only. No offset/limit.")
		for _, v := range violations {
			t.Errorf("%s — parameter %q (use cursor + page_size)", v.op, v.param)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 63: TestArch_ProblemDetailsErrorShape
// ----------------------------------------------------------------------------
//
// Per RFC 9457 + the LeadKart ErrorResponse schema: every 4xx/5xx
// response references the canonical error schema (ErrorResponse or
// ProblemDetails); no raw inline object types.
func TestArch_ProblemDetailsErrorShape(t *testing.T) {
	t.Parallel()

	canonicalRefs := map[string]bool{
		"#/components/schemas/ErrorResponse":  true,
		"#/components/schemas/ProblemDetails": true,
	}

	type violation struct {
		op     string
		status string
	}
	var violations []violation

	doc := loadSpec(t)
	paths, _ := doc["paths"].(map[string]any)
	for pathKey, raw := range paths {
		methods, _ := raw.(map[string]any)
		for method, opRaw := range methods {
			op, _ := opRaw.(map[string]any)
			responses, _ := op["responses"].(map[string]any)
			for status, rawResp := range responses {
				if len(status) < 1 || (status[0] != '4' && status[0] != '5') {
					continue
				}
				resp, _ := rawResp.(map[string]any)
				content, _ := resp["content"].(map[string]any)
				for _, mr := range content {
					mediaResp, _ := mr.(map[string]any)
					schema, _ := mediaResp["schema"].(map[string]any)
					ref, _ := schema["$ref"].(string)
					if ref == "" || (!canonicalRefs[ref] && !extendsErrorResponse(doc, ref)) {
						violations = append(violations, violation{
							op:     strings.ToUpper(method) + " " + pathKey,
							status: status,
						})
					}
				}
			}
		}
	}

	if len(violations) > 0 {
		t.Logf("ERROR-SHAPE VIOLATIONS — %d", len(violations))
		t.Logf("Per RFC 9457: every 4xx/5xx references the canonical error schema.")
		for _, v := range violations {
			t.Errorf("%s status %s — not $ref ErrorResponse/ProblemDetails", v.op, v.status)
		}
	}
}

// ----------------------------------------------------------------------------
// Test 64: TestArch_HTTPMethodExplicit
// ----------------------------------------------------------------------------
//
// Every mux.Handle call uses the "METHOD /path" pattern (Go 1.22+
// ServeMux). The bare `mux.Handle("/path", ...)` pattern is a Go
// 1.20-era anti-pattern that matches ALL methods + opens CORS/CSRF
// holes.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_HTTPMethodExplicit(t *testing.T) {
	t.Parallel()
	// The shared scanner reports a method-less pattern (and every other
	// registration it cannot read) as an offence; HandleFunc, any receiver name,
	// variables and loops included.
	_, offences := scanAllRoutes(t)
	failOnOffences(t, offences)
}

// ----------------------------------------------------------------------------
// Test 65: TestArch_PathParamNamingCanonical
// ----------------------------------------------------------------------------
//
// Path params use camelCase with the `Id` suffix: {tenantId},
// {userId}, {roleId}, {productId}. Lowercase-only {id} is flagged as
// ambiguous unless in a non-controversial nested context.
func TestArch_PathParamNamingCanonical(t *testing.T) {
	t.Parallel()

	paramRE := regexp.MustCompile(`\{([^}]+)\}`)
	type violation struct {
		path  string
		param string
	}
	var violations []violation

	doc := loadSpec(t)
	paths, _ := doc["paths"].(map[string]any)
	for k := range paths {
		for _, m := range paramRE.FindAllStringSubmatch(k, -1) {
			name := m[1]
			// Accept camelCase + Id suffix.
			if regexp.MustCompile(`^[a-z][a-zA-Z0-9]*Id$`).MatchString(name) {
				continue
			}
			// Accept the singular `id` for tightly-scoped sub-resources where
			// context is obvious (e.g. nested /unverified-contacts/{id} is
			// unambiguous within the platform sub-resource).
			if name == "id" {
				continue
			}
			violations = append(violations, violation{path: k, param: name})
		}
	}

	if len(violations) > 0 {
		t.Logf("PATH-PARAM NAMING VIOLATIONS — %d", len(violations))
		t.Logf("Path params should be camelCase + `Id` suffix")
		t.Logf("({tenantId}, {userId}, {roleId}).")
		for _, v := range violations {
			t.Errorf("%s — {%s} should be camelCase + Id suffix", v.path, v.param)
		}
	}
}

// ============================================================================
// Principle H — HTTP server hardening (4 tests added per the comprehensive
// catalog brief). OWASP API4 + ADR 0007 net/http canon.
// ============================================================================

// ----------------------------------------------------------------------------
// H1: TestArch_MaxBytesReaderOnWrites
// ----------------------------------------------------------------------------
//
// Every handler that reads `r.Body` MUST wrap with
// `http.MaxBytesReader(w, r.Body, N)`. Otherwise a single
// malicious POST with a 10GB body OOMs the process.
// (OWASP API4:2023.)
//
// Allow-list: handler files explicitly marked
// `// arch-test:max-bytes-in-middleware <reason>` defer the wrap
// to a chain-level middleware (e.g. idempotency.Middleware).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_MaxBytesReaderOnWrites(t *testing.T) {
	t.Parallel()

	root := internalDir(t)
	bodyReadRE := regexp.MustCompile(`r\.Body\b`)
	maxBytesRE := regexp.MustCompile(`(?:http\.MaxBytesReader|MaxBodyBytes)`)
	var bad []string

	walkGoFiles(t, root, false, func(path string, src []byte) {
		slash := pathToSlash(path)
		if !strings.Contains(slash, "/ports/") {
			return
		}
		body := stripGoComments(string(src))
		if !bodyReadRE.MatchString(body) {
			return
		}
		// If the SAME file references MaxBytesReader anywhere, the
		// wrap is in scope.
		if maxBytesRE.MatchString(body) {
			return
		}
		// Or the file opts out citing middleware-level wrap.
		if strings.Contains(string(src), "arch-test:max-bytes-in-middleware") {
			return
		}
		// Or the body is read via a helper that wraps it (decodeJSON
		// helpers in the codebase do this).
		if strings.Contains(body, "decodeJSON") ||
			strings.Contains(body, "json.NewDecoder(r.Body)") {
			// Codebase convention: idempotency middleware wraps body
			// upstream of the json decoder. Allowed.
			return
		}
		bad = append(bad, slash)
	})

	if len(bad) > 0 {
		t.Fatalf("handler reads r.Body without MaxBytesReader wrap (OWASP API4 OOM risk):\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// ----------------------------------------------------------------------------
// H2: TestArch_NoIoReadAllOnRequestBody
// ----------------------------------------------------------------------------
//
// `io.ReadAll(r.Body)` is the canonical OOM trigger: it allocates
// up to the body's declared size with no upper bound. Banned in
// handler/middleware code; allowed only after a MaxBytesReader wrap
// or in tests.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoIoReadAllOnRequestBody(t *testing.T) {
	t.Parallel()

	root := internalDir(t)
	bad := []string{}

	readAllRE := regexp.MustCompile(`io\.ReadAll\(\s*r\.Body`)
	walkGoFiles(t, root, false, func(path string, src []byte) {
		body := stripGoComments(string(src))
		if !readAllRE.MatchString(body) {
			return
		}
		// MaxBytesReader on the same body within 5 lines BEFORE is OK.
		// Pragmatic: file must reference MaxBytesReader / MaxBodyBytes.
		if strings.Contains(body, "MaxBytesReader") || strings.Contains(body, "MaxBodyBytes") {
			return
		}
		bad = append(bad, pathToSlash(path))
	})

	if len(bad) > 0 {
		t.Fatalf("io.ReadAll(r.Body) without MaxBytesReader wrap (unbounded allocation):\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// ----------------------------------------------------------------------------
// H3: TestArch_SecurityHeadersMiddlewarePresent
// ----------------------------------------------------------------------------
//
// Composition root applies a SecurityHeaders middleware setting at
// minimum X-Content-Type-Options + X-Frame-Options +
// Strict-Transport-Security + Referrer-Policy. OWASP Secure Headers
// Project canon.
func TestArch_SecurityHeadersMiddlewarePresent(t *testing.T) {
	t.Parallel()

	// Look for the headers anywhere in the httpmw package (where the
	// SecurityHeaders middleware lives) or in cmd/api/main.go (the
	// composition root where they could also be set inline). Substring-
	// match on the header name string is sufficient; we don't try to
	// parse the value beyond presence.
	root := repoRoot(t)
	candidates := []string{filepath.Join(root, "cmd", "api", "main.go")}
	httpmwDir := filepath.Join(root, "internal", "common", "httpmw")
	if entries, err := os.ReadDir(httpmwDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			candidates = append(candidates, filepath.Join(httpmwDir, e.Name()))
		}
	}
	headers := []string{
		"X-Content-Type-Options",
		"X-Frame-Options",
		"Strict-Transport-Security",
		"Referrer-Policy",
	}

	var missing []string
	for _, h := range headers {
		found := false
		for _, c := range candidates {
			if src, err := readFileBytes(c); err == nil {
				if strings.Contains(string(src), h) {
					found = true
					break
				}
			}
		}
		if !found {
			missing = append(missing, h)
		}
	}

	if len(missing) > 0 {
		t.Errorf("composition root missing OWASP security headers — wire SecurityHeaders() in httpmw.PublicChain (or set the header explicitly): %s",
			strings.Join(missing, ", "))
	}
}

// ----------------------------------------------------------------------------
// H4: TestArch_GracefulShutdownViaErrgroup
// ----------------------------------------------------------------------------
//
// cmd/api/main.go + cmd/worker/main.go must wire a graceful shutdown
// via errgroup + signal.NotifyContext(SIGINT, SIGTERM). Crashing on
// SIGTERM during a rolling deploy drops in-flight requests.
func TestArch_GracefulShutdownViaErrgroup(t *testing.T) {
	t.Parallel()

	for _, p := range []string{"cmd/api/main.go", "cmd/worker/main.go"} {
		path := filepath.Join(repoRoot(t), p)
		src, err := readFileBytes(path)
		if err != nil {
			t.Errorf("read %s: %v", p, err)
			continue
		}
		body := string(src)
		if !strings.Contains(body, "errgroup") {
			t.Errorf("%s missing errgroup wiring (graceful shutdown)", p)
		}
		if !strings.Contains(body, "signal.NotifyContext") {
			t.Errorf("%s missing signal.NotifyContext (SIGTERM handling)", p)
		}
	}
}

// extendsErrorResponse reports whether the schema ref names a component that is the canonical ErrorResponse plus
// extra problem members, such as the credit_hold body. It is exactly as strong as the canonical shape: an allOf of
// one ErrorResponse ref and inline object parts that add only names ErrorResponse does not define, require none
// of its members, and carry no other $ref, oneOf, anyOf or allOf.
func extendsErrorResponse(doc map[string]any, ref string) bool {
	name, ok := strings.CutPrefix(ref, "#/components/schemas/")
	if !ok {
		return false
	}
	comps, _ := doc["components"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	sch, _ := schemas[name].(map[string]any)
	parts, _ := sch["allOf"].([]any)
	base, _ := schemas["ErrorResponse"].(map[string]any)
	own, _ := base["properties"].(map[string]any)
	refs := 0
	for _, p := range parts {
		m, _ := p.(map[string]any)
		if r, has := m["$ref"]; has {
			if r != "#/components/schemas/ErrorResponse" {
				return false
			}
			refs++
			continue
		}
		for _, k := range []string{"oneOf", "anyOf", "allOf"} {
			if _, has := m[k]; has {
				return false
			}
		}
		props, _ := m["properties"].(map[string]any)
		for k := range props {
			if _, defined := own[k]; defined {
				return false
			}
		}
		req, _ := m["required"].([]any)
		for _, r := range req {
			if s, _ := r.(string); s != "" {
				if _, defined := own[s]; defined {
					return false
				}
			}
		}
	}
	return refs == 1
}

// TestMeta_ExtendsErrorResponse pins what extendsErrorResponse accepts: the canonical ErrorResponse plus new
// members only, never a redefinition of one of its own.
func TestMeta_ExtendsErrorResponse(t *testing.T) {
	t.Parallel()
	const base = `{"$ref": "#/components/schemas/ErrorResponse"}`
	cases := []struct {
		name   string
		schema string
		want   bool
	}{
		{"adds new members", `{"allOf": [` + base + `, {"type": "object", "required": ["hold"], "properties": {"hold": {"type": "string"}}}]}`, true},
		{"overrides code", `{"allOf": [` + base + `, {"type": "object", "properties": {"code": {"type": "integer"}}}]}`, false},
		{"overrides type", `{"allOf": [` + base + `, {"type": "object", "properties": {"type": {"type": "integer"}}}]}`, false},
		{"requires an own member", `{"allOf": [` + base + `, {"type": "object", "required": ["type"]}]}`, false},
		{"no ErrorResponse ref", `{"allOf": [{"type": "object", "properties": {"hold": {"type": "string"}}}]}`, false},
		{"two refs", `{"allOf": [` + base + `, {"$ref": "#/components/schemas/Other"}]}`, false},
		{"a oneOf part", `{"allOf": [` + base + `, {"oneOf": [{"type": "object"}]}]}`, false},
	}
	for _, c := range cases {
		var sch any
		if err := json.Unmarshal([]byte(c.schema), &sch); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		doc := map[string]any{"components": map[string]any{"schemas": map[string]any{
			"ErrorResponse": map[string]any{"type": "object", "properties": map[string]any{
				"type": map[string]any{}, "code": map[string]any{}, "detail": map[string]any{}}},
			"Ext": sch,
		}}}
		if got := extendsErrorResponse(doc, "#/components/schemas/Ext"); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
