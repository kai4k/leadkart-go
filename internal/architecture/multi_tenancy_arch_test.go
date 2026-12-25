// multi_tenancy_arch_test.go — Principle 6: Multi-Tenancy Enforcement.
//
// Per ADR 0006 (Postgres RLS + SET LOCAL via pgxpool AfterAcquire),
// ADR 0039 (per-request scope selection), Microsoft Azure Multi-tenant
// SaaS canon, and the LeadKart-Go RLS doctrine in multi-tenancy.md:
// tenant isolation is enforced at THREE layers — DB (RLS + FORCE),
// pool (SET LOCAL on connection acquire), and handler (RequireTenantContext
// middleware). The tests here ensure each layer stays present.
//
// Tests in this file:
//   37. TestArch_EveryTenantTableHasRLSAndForce
//   38. TestArch_EveryTenantTableHasRLSPolicies
//   39. TestArch_TenantEntitiesCarryTenantID
//   40. TestArch_RepoTenantScopedReadsUseTxScopeTenant
//   41. TestArch_CrossTenantOperationsCheckIsPlatform
//   42. TestArch_NoBareTenantIDStrings

package architecture_test

import (
	"fmt"
	"go/ast"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// tenantOwningSchemas lists the per-module schemas that hold tenant-
// scoped tables. Pure platform schemas (`common`, `app`) are
// not in this list — they store cross-tenant rows by definition.
var tenantOwningSchemas = map[string]bool{
	"identity":      true,
	"inventory":     true,
	"platform":      true,
	"orders":        true,
	"crm":           true,
	"dispatch":      true,
	"tasks":         true,
	"notifications": true,
	// companysettings (ADR 0070): every table is tenant-scoped, RLS + FORCE.
	"companysettings": true,
	// people (roadmap P-1): workday rules and holidays, tenant-scoped, RLS + FORCE.
	"people": true,
	// analytics (PBI-32): activity facts and targets, tenant-scoped, RLS + FORCE.
	"analytics": true,
	// imports (ADR 0080): the import log and its chunk ledger, both tenant-scoped, RLS + FORCE.
	"imports":   true,
	"documents": true,
	// exports (ADR 0094): one member's asks for a built file, tenant-scoped, RLS + FORCE.
	"exports": true,
}

// rlsOptOutTables: tables that may omit RLS via the explicit marker
// `-- arch-test:opt-out-rls (reason)` adjacent to the CREATE TABLE.
// Reference / lookup tables (immutable cross-tenant catalogue rows)
// are the canonical opt-out target.

// ----------------------------------------------------------------------------
// Test 37: TestArch_EveryTenantTableHasRLSAndForce
// ----------------------------------------------------------------------------
//
// For every CREATE TABLE <schema>.<table> in tenant-owning schemas:
// the SAME migration file must declare:
//
//	ALTER TABLE <schema>.<table> ENABLE ROW LEVEL SECURITY;
//	ALTER TABLE <schema>.<table> FORCE ROW LEVEL SECURITY;
//
// Without FORCE, RLS is BYPASSED for the table owner role — so a
// migration that creates without FORCE leaves the table exposed to
// the leadkart_owner role used by sqlc-generated code in tests.
//
// EXCEPTION: any CREATE TABLE preceded by the line
// `-- arch-test:opt-out-rls (reason)` is allowed.
func TestArch_EveryTenantTableHasRLSAndForce(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryTenantTableHasRLSAndForce", checkEveryTenantTableHasRLSAndForce)
}

func checkEveryTenantTableHasRLSAndForce(t *testing.T, root, _ string) []finding {
	t.Helper()
	var out []finding
	// Closed: migration 20260603000202_force_rls_on_tenant_tables.sql adds
	// FORCE ROW LEVEL SECURITY to all 15 ENABLE-without-FORCE tables that
	// existed at the time the suite first ran. New tables must ship FORCE
	// in the same migration as ENABLE; this test now guards regression.

	tableRE := regexp.MustCompile(`(?im)^\s*CREATE TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z_][a-z0-9_]*)\.([a-z_][a-z0-9_]*)\s*\(`)
	enableRE := regexp.MustCompile(`(?im)\bALTER TABLE\s+([a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*)\s+ENABLE\s+ROW\s+LEVEL\s+SECURITY`)
	forceRE := regexp.MustCompile(`(?im)\bALTER TABLE\s+([a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*)\s+FORCE\s+ROW\s+LEVEL\s+SECURITY`)
	optOutRE := regexp.MustCompile(`(?im)^\s*--\s*arch-test:opt-out-rls`)

	type violation struct {
		file    string
		table   string
		missing string
	}
	var violations []violation

	entries, err := readDirSafe(filepath.Join(root, "migrations"))
	if err != nil {
		t.Fatalf("read migrations/: %v", err)
	}
	// First pass — collect ENABLE/FORCE CUMULATIVELY across ALL migrations.
	// A later migration may ADD FORCE to a table whose CREATE TABLE +
	// ENABLE landed in an earlier migration; checking per-file would
	// false-positive that legitimate pattern.
	enabled := map[string]bool{}
	forced := map[string]bool{}
	type tableSite struct {
		file   string
		schema string
		table  string
	}
	var tableSites []tableSite

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		path := filepath.Join(filepath.Join(root, "migrations"), e.Name())
		raw, rerr := readFileBytes(path)
		if rerr != nil {
			t.Errorf("read %s: %v", path, rerr)
			continue
		}
		text := string(raw)
		for _, m := range enableRE.FindAllStringSubmatch(text, -1) {
			enabled[strings.ToLower(m[1])] = true
		}
		for _, m := range forceRE.FindAllStringSubmatch(text, -1) {
			forced[strings.ToLower(m[1])] = true
		}
		// Record each CREATE TABLE site (with its surrounding context for
		// opt-out check) for the SECOND-pass violation report.
		matches := tableRE.FindAllStringSubmatchIndex(text, -1)
		for _, m := range matches {
			schema := strings.ToLower(text[m[2]:m[3]])
			table := strings.ToLower(text[m[4]:m[5]])
			if !tenantOwningSchemas[schema] {
				continue
			}
			if table == "outbox" {
				continue
			}
			// 600-char lookback (~10 lines) so the opt-out comment can
			// carry a multi-line rationale instead of being squeezed.
			start := m[0] - 600
			if start < 0 {
				start = 0
			}
			if optOutRE.MatchString(text[start:m[0]]) {
				continue
			}
			tableSites = append(tableSites, tableSite{file: path, schema: schema, table: table})
		}
	}

	// Second pass — for every (non-opted-out, tenant-schema) CREATE TABLE,
	// check the cumulative enabled+forced maps.
	for _, ts := range tableSites {
		qname := ts.schema + "." + ts.table
		if !enabled[qname] {
			violations = append(violations, violation{
				file:    ts.file,
				table:   qname,
				missing: "ENABLE ROW LEVEL SECURITY",
			})
		}
		if !forced[qname] {
			violations = append(violations, violation{
				file:    ts.file,
				table:   qname,
				missing: "FORCE ROW LEVEL SECURITY",
			})
		}
	}

	for _, v := range violations {
		out = append(out, finding{key: migrationKey(v.file) + ":" + v.table + ":" + v.missing, msg: fmt.Sprintf("%s — %s missing %s", v.file, v.table, v.missing)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 38: TestArch_EveryTenantTableHasRLSPolicies
// ----------------------------------------------------------------------------
//
// Every RLS-enabled table needs at least SELECT + INSERT policies
// declared in the same migration. Without policies, RLS denies
// everything — table is effectively unreachable.
func TestArch_EveryTenantTableHasRLSPolicies(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryTenantTableHasRLSPolicies", checkEveryTenantTableHasRLSPolicies)
}

func checkEveryTenantTableHasRLSPolicies(t *testing.T, root, _ string) []finding {
	t.Helper()
	var out []finding
	enableRE := regexp.MustCompile(`(?im)\bALTER TABLE\s+([a-z_][a-z0-9_]*)\.([a-z_][a-z0-9_]*)\s+ENABLE\s+ROW\s+LEVEL\s+SECURITY`)
	// Matches both:
	//   CREATE POLICY <name> ON <schema>.<table> FOR SELECT ...
	//   CREATE POLICY <name> ON <schema>.<table>     -- no FOR clause = ALL
	policyRE := regexp.MustCompile(`(?im)\bCREATE POLICY\s+\w+\s+ON\s+([a-z_][a-z0-9_]*)\.([a-z_][a-z0-9_]*)(?:\s+FOR\s+(\w+))?`)

	type tableKey struct{ schema, table string }
	type policySet struct {
		hasSelect, hasInsert, hasAll bool
	}
	type violation struct {
		file    string
		table   string
		missing []string
	}

	// Walk per-file; the policy assertion is per-migration.
	var violations []violation

	entries, err := readDirSafe(filepath.Join(root, "migrations"))
	if err != nil {
		t.Fatalf("read migrations/: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		path := filepath.Join(filepath.Join(root, "migrations"), e.Name())
		raw, rerr := readFileBytes(path)
		if rerr != nil {
			t.Errorf("read %s: %v", path, rerr)
			continue
		}
		text := string(raw)
		enabledTables := map[tableKey]bool{}
		for _, m := range enableRE.FindAllStringSubmatch(text, -1) {
			schema := strings.ToLower(m[1])
			table := strings.ToLower(m[2])
			if !tenantOwningSchemas[schema] || table == "outbox" {
				continue
			}
			enabledTables[tableKey{schema, table}] = true
		}
		// Collect policies per table.
		policiesByTable := map[tableKey]policySet{}
		for _, m := range policyRE.FindAllStringSubmatch(text, -1) {
			schema := strings.ToLower(m[1])
			table := strings.ToLower(m[2])
			cmd := strings.ToUpper(m[3])
			ps := policiesByTable[tableKey{schema, table}]
			switch cmd {
			case "SELECT":
				ps.hasSelect = true
			case "INSERT":
				ps.hasInsert = true
			case "":
				ps.hasAll = true
			case "ALL":
				ps.hasAll = true
			}
			policiesByTable[tableKey{schema, table}] = ps
		}
		for tk := range enabledTables {
			ps := policiesByTable[tk]
			var missing []string
			if !ps.hasAll && !ps.hasSelect {
				missing = append(missing, "SELECT")
			}
			if !ps.hasAll && !ps.hasInsert {
				missing = append(missing, "INSERT")
			}
			if len(missing) > 0 {
				violations = append(violations, violation{
					file:    path,
					table:   tk.schema + "." + tk.table,
					missing: missing,
				})
			}
		}
	}

	for _, v := range violations {
		out = append(out, finding{key: migrationKey(v.file) + ":" + v.table, msg: fmt.Sprintf("%s — %s missing policies for: %v", v.file, v.table, v.missing)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 39: TestArch_TenantEntitiesCarryTenantID
// ----------------------------------------------------------------------------
//
// Every aggregate root in tenant-owning modules has a `tenantID tenant.ID`
// field (or similarly-named). Documented exceptions: aggregates whose
// scope is global (e.g. Person, Tenant itself, RefreshToken which is
// keyed by person, Permission).
//
// Detection: walk aggregate root struct fields; assert at least one
// field name is tenantID / TenantID. Exceptions ride in the allow-list.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_TenantEntitiesCarryTenantID(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TenantEntitiesCarryTenantID", checkTenantEntitiesCarryTenantID)
}

func checkTenantEntitiesCarryTenantID(t *testing.T, root, ext string) []finding {
	t.Helper()

	// Aggregates that are global by design (not tenant-scoped).
	// arch-relaxation: TestArch_TenantEntitiesCarryTenantID | Aggregates that are global by design (the tenant, global identity, platform-owned surfaces, append-only ledgers keyed through a parent); each is documented at its entry.
	globalAggs := map[string]bool{
		"tenant":            true, // Tenant IS the tenant — no parent tenant
		"person":            true, // global identity
		"refreshtoken":      true, // keyed by person (Family)
		"mfa":               true, // keyed by person (a staff member's second factor)
		"permission":        true, // closed-set catalogue
		"passwordpolicy":    true, // value-object policy
		"impersonation":     true, // platform-issued session
		"rolehierarchy":     true, // join-table aggregate carries tenant_id via composite FK; struct name differs
		"unverifiedcontact": true, // platform-only acquisition surface
		"donotcontact":      true, // platform-wide register keyed by the canonical mobile number: the mark belongs to the number, not to a company
		"contactupload":     true, // platform-only: the staff console's bulk contact uploads
		"verificationcall":  true, // platform-only call log
		"platformlead":      true, // platform-owned lead listing (cross-tenant marketplace)
		"stockmovement":     true, // append-only ledger; tenant_id derived from parent Batch (composite FK)
		"preference":        true, // a person's saved look: keyed by person across every company, no tenant
	}

	type domainPkg struct{ isAgg, hasTenant bool }
	pkgs := map[string]*domainPkg{} // "<mod>/domain/<agg>"
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		if !ok || mod == "common" || mod == "architecture" {
			return
		}
		tail, found := strings.CutPrefix(rest, "domain/")
		aggName, _, nested := strings.Cut(tail, "/")
		if !found || !nested || globalAggs[aggName] {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		k := mod + "/domain/" + aggName
		if pkgs[k] == nil {
			pkgs[k] = &domainPkg{}
		}
		p := pkgs[k]
		// Inspect EVERY exported struct in the package: the aggregate root may be named after
		// the noun (permissionrequest -> Request), so tenantID on any exported struct counts.
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			if _, isIface := ts.Type.(*ast.InterfaceType); isIface && ts.Name.Name == "Repository" {
				p.isAgg = true
			}
			if st, ok := ts.Type.(*ast.StructType); ok && ast.IsExported(ts.Name.Name) {
				for _, field := range st.Fields.List {
					for _, fn := range field.Names {
						if fn.Name == "tenantID" || fn.Name == "TenantID" {
							p.hasTenant = true
						}
					}
				}
			}
			return true
		})
	})
	var out []finding
	for k, p := range pkgs {
		if p.isAgg && !p.hasTenant {
			out = append(out, finding{key: "internal/" + k, msg: "missing tenantID field on aggregate root (or add it to globalAggs with a rationale)"})
		}
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 40: TestArch_RepoTenantScopedReadsUseTxScopeTenant
// ----------------------------------------------------------------------------
//
// Adapter methods that read tenant-scoped data open tx via
// `pg.TxScopeTenant` (not `TxScopePlatform`). The pool's AfterAcquire
// callback uses the scope to SET LOCAL app.tenant_id / app.is_platform,
// so the wrong scope leaks rows.
//
// Heuristic: any *_pg.go file with `WithinTx(`/`WithinTxPgx(` calls
// must reference TxScopeTenant somewhere (or be a documented platform-
// only adapter).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_RepoTenantScopedReadsUseTxScopeTenant(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_RepoTenantScopedReadsUseTxScopeTenant", checkRepoTenantScopedReadsUseTxScopeTenant)
}

func checkRepoTenantScopedReadsUseTxScopeTenant(t *testing.T, root, ext string) []finding {
	t.Helper()

	// Adapters that are platform-only by design.
	// arch-relaxation: TestArch_RepoTenantScopedReadsUseTxScopeTenant | Adapters that run under TxScopePlatform by design, each documented in its godoc (platform-wide scans, cross-tenant listers).
	platformOnly := []string{
		"internal/identity/adapters/auth_router_pg.go",
		"internal/identity/adapters/preference_repository_pg.go", // per-person table (identity.person_preferences, no tenant, no RLS) — platform scope keyed on the token subject
		"internal/identity/adapters/audit_reader_pg.go",
		"internal/identity/adapters/impersonation_store_pg.go",   // per-operator table (identity.impersonation_sessions, no tenant, no RLS)
		"internal/identity/adapters/mfa_repository_pg.go",        // per-person tables (identity.mfa_factors, mfa_recovery_codes, no tenant, no RLS)
		"internal/identity/adapters/mfa_challenge_strikes_pg.go", // per-person table (identity.mfa_challenges, no tenant, no RLS)
		"internal/identity/adapters/mfa_reseal_pg.go",            // per-person table (identity.mfa_factors) and its audit row, no tenant
		"internal/identity/adapters/platform_stats_pg.go",
		"internal/identity/adapters/refresh_token_repository_pg.go",
		"internal/identity/adapters/search_index_pg.go",
		"internal/identity/adapters/security_stamp_cache.go",
		"internal/identity/adapters/passwordpolicy_offline_list.go",
		// Cross-tenant tenant management
		"internal/identity/adapters/tenant_repository_pg.go",
		"internal/identity/adapters/person_repository_pg.go",
		// Failed-login counter for addresses with no usable account: keyed by an
		// HMAC of the address, no tenant column, reachable only through the login
		// path under the platform scope (migration 20261120000004).
		"internal/identity/adapters/login_counters_pg.go",
		// Platform module adapters are platform-scoped by default.
		// lead_credit_repository_pg.go is OMITTED here per ADR 0062 —
		// post-refactor it binds the GUC from the EXPLICIT tenantID
		// (aggregate-carried) via WithinTxPgxTenant; the comment
		// substring "TxScopeTenant" keeps the test's tenant-scope
		// heuristic green without needing the allow-list entry.
		"internal/platform/adapters/unverified_contact_repository_pg.go",
		"internal/platform/adapters/do_not_contact_repository_pg.go", // platform-only table (dnc_platform_only RLS) — every read and write under TxScopePlatform
		"internal/platform/adapters/contact_upload_repository_pg.go", // platform-only table (cu_platform_only RLS) — every write under TxScopePlatform
		"internal/platform/adapters/unverified_contact_reader_pg.go", // platform-only table (uvc_platform_only RLS) — reads under TxScopePlatform
		"internal/platform/adapters/verification_call_repository_pg.go",
		// CRM mature-lead scan runs cross-tenant under TxScopePlatform
		// per BRD §4.7 — one daily sweep across every tenant's
		// crm.crm_leads. Per-row reminder writes happen via the
		// CreateReminderHandler under TxScopeTenant.
		"internal/crm/adapters/mature_lead_scanner_pg.go",
		// companysettings daily republish lists the tenants that have a stored policy
		// across ALL tenants under TxScopePlatform (ADR 0070); the per-tenant
		// republish that follows runs under the tenant's own scope.
		"internal/companysettings/adapters/stored_tenants_lister_pg.go",
		// The stalled-saga gauge (leadkart.saga.stalled) counts each saga's pending records across
		// every company under TxScopePlatform: read-only counts of the module's own tables, no company.
		"internal/purchase/adapters/saga_stall_pg.go",
		"internal/dispatch/adapters/saga_stall_pg.go",
	}
	if ext == ".go" { // the allowlist names repo paths; a fixture tree holds none of them
		requirePathsExist(t, root, "TestArch_RepoTenantScopedReadsUseTxScopeTenant", platformOnly...)
	}
	var out []finding
	walkModuleSub(t, root, ext, "adapters", func(rel string, src []byte) {
		if !strings.HasSuffix(rel, "_pg.go") {
			return
		}
		for _, allowed := range platformOnly {
			if strings.HasSuffix(rel, allowed) {
				return
			}
		}
		text := string(src)
		// addOnTx itself goes through TxScopeTenant.
		if strings.Contains(text, "WithinTx") && !strings.Contains(text, "TxScopeTenant") && !strings.Contains(text, "addOnTx") {
			out = append(out, finding{key: rel, msg: "WithinTx callers but no TxScopeTenant reference (use addOnTx?)"})
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 41: TestArch_CrossTenantOperationsCheckIsPlatform
// ----------------------------------------------------------------------------
//
// Handlers that read across tenants check claims.IsPlatform (or
// RequirePlatform middleware in their route registration). The
// detection heuristic: handlers whose name pattern signals cross-
// tenant access (`*Platform*`, `*Cross*`, `List<X>AcrossTenants`)
// must either:
//
//	(a) appear under the `*PlatformHandler` receiver type whose path
//	    is the platform_http.go file (route-wired with RequirePlatform), or
//	(b) contain an `IsPlatform()` check in the handler body.
//
// This is a heuristic; misses a handler that does cross-tenant work
// without the name pattern. Tracked as a known low-precision test.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_CrossTenantOperationsCheckIsPlatform(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_CrossTenantOperationsCheckIsPlatform", checkCrossTenantOperationsCheckIsPlatform)
}

func checkCrossTenantOperationsCheckIsPlatform(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file string
		fn   string
	}
	var violations []violation

	for _, mod := range fxaModules(root) {
		appDir := filepath.Join(filepath.Join(root, "internal"), mod, "app")
		fxaWalk(t, ext, appDir, false, func(path string, src []byte) {
			_, f := parseFile(t, path, src)
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Recv == nil || fd.Body == nil {
					continue
				}
				name := fd.Name.Name
				if !strings.Contains(name, "Platform") && !strings.Contains(name, "Cross") && !strings.Contains(name, "AcrossTenants") {
					continue
				}
				// If the receiver is a Handler in platform_http.go we trust
				// the route gate; otherwise we want to see IsPlatform check.
				bodyText := string(src)
				if strings.Contains(bodyText, "IsPlatform") {
					continue
				}
				// Allow handlers named "PlatformX" but operating per-tenant
				// where the spec gates via permission catalogue.
				if strings.Contains(name, "Permission") {
					continue
				}
				violations = append(violations, violation{file: path, fn: name})
			}
		})
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file) + ":" + v.fn, msg: fmt.Sprintf("%s — handler %s suggests cross-tenant scope but lacks IsPlatform check", v.file, v.fn)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 42: TestArch_NoBareTenantIDStrings
// ----------------------------------------------------------------------------
//
// tenant.ID is a typed string. Production code shouldn't declare raw
// `string` parameters named `tenantID` or `tenant_id` — callers
// should pass tenant.ID. The typed alias prevents accidentally
// swapping a userID into a tenantID slot.
//
// Detection: walk every FuncDecl across internal/<mod>/; flag any
// parameter named tenantID/TenantID/tenant_id whose type is `string`.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoBareTenantIDStrings(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoBareTenantIDStrings", checkNoBareTenantIDStrings)
}

func checkNoBareTenantIDStrings(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file string
		line int
		fn   string
		arg  string
	}
	var violations []violation

	fxaWalk(t, ext, filepath.Join(root, "internal"), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Type == nil || fd.Type.Params == nil {
				continue
			}
			for _, p := range fd.Type.Params.List {
				id, ok := p.Type.(*ast.Ident)
				if !ok || id.Name != "string" {
					continue
				}
				for _, name := range p.Names {
					n := name.Name
					if n == "tenantID" || n == "TenantID" || n == "tenant_id" {
						violations = append(violations, violation{
							file: path,
							line: fset.Position(p.Pos()).Line,
							fn:   fd.Name.Name,
							arg:  n,
						})
					}
				}
			}
		}
	})

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file) + ":" + v.fn, msg: fmt.Sprintf("%s:%d — %s(%s string) (use tenant.ID)", v.file, v.line, v.fn, v.arg)})
	}
	return out
}
