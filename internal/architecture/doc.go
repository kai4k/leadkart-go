// Package architecture is the LeadKart-Go architectural fitness-function
// suite — a CI-time gate that converts the project's ADR catalog into
// mechanically-enforced tests.
//
// Per Ford / Parsons / Kua "Building Evolutionary Architectures" (2017):
// fitness functions prevent architectural drift. Without them, ADRs rot into
// aspirational documentation. Cross-module + global-invariant tests live here;
// per-module tests live alongside their modules.
//
// Tests are organised by DESIGN PRINCIPLE, not by symptom.
//
// Round-1 catalog (98 tests; numbering stable):
//
//	P1  Pure Domain                — pure_domain_arch_test.go         (10)
//	P2  Explicit DI                — explicit_di_arch_test.go         ( 5)
//	P3  Aggregate Invariants       — aggregate_invariants_arch_test.go( 8)
//	P4  Event-Driven Communication — eda_arch_test.go                 ( 6)
//	P5  Persistence as Adapter     — persistence_arch_test.go         ( 9 *)
//	P6  Multi-Tenancy Enforcement  — multi_tenancy_arch_test.go       ( 6)
//	P7  Auth in Middleware         — auth_middleware_arch_test.go     ( 5)
//	P8  Concurrency Safety         — concurrency_arch_test.go         ( 4)
//	P9  Modern Go Idioms           — modern_go_arch_test.go           ( 7)
//	P10 URL / API Conformance      — url_api_arch_test.go             ( 8)
//	P11 DB Schema Hygiene          — db_schema_arch_test.go           (15)
//	P12 Observability Uniformity   — observability_arch_test.go       ( 8)
//	P13 Performance Discipline     — performance_arch_test.go         ( 5)
//	P14 Meta / Process             — meta_arch_test.go                ( 2)
//	                                                                  ---
//	                                                                   98
//
// Round-2 expansion (June 2026 — ~109 net new tests):
//
//	A   sqlc + pgx discipline      — sqlc_arch_test.go                ( 8)
//	B   goose-migration            — db_schema_arch_test.go (B1..B6)  ( 6)
//	C   Watermill messaging deep   — eda_arch_test.go (C1..C5)        ( 5)
//	D   JWT / crypto deep          — auth_middleware_arch_test.go     ( 7)
//	E   Cache discipline           — cache_arch_test.go               ( 7)
//	F   Context discipline         — context_arch_test.go             ( 6)
//	G   Resource cleanup           — resource_cleanup_arch_test.go    ( 5)
//	H   HTTP server hardening      — url_api_arch_test.go (H1..H4)    ( 4)
//	I   River background jobs      — jobs_arch_test.go                ( 4)
//	J   Testing discipline         — testing_arch_test.go             ( 5)
//	K   Generics                   — generics_arch_test.go            ( 3)
//	L   CGO + build determinism    — meta_arch_test.go (L1..L3)       ( 3)
//	M   Error handling deep        — error_handling_arch_test.go      ( 8)
//	N   Audit log discipline       — audit_arch_test.go               ( 4)
//	O   Rate limiting              — rate_limit_arch_test.go          ( 3)
//	P   Lint / static analysis     — lint_arch_test.go                ( 4)
//	Q   Numeric precision          — modern_go_arch_test.go (Q1..Q2)  ( 2)
//	R   Timezone discipline        — modern_go_arch_test.go (R1..R3)  ( 3)
//	S   CQRS discipline            — persistence_arch_test.go (S1..S3)( 3)
//	T   Folder + file conventions  — layout_arch_test.go              ( 7)
//	U   Documentation discipline   — meta_arch_test.go (U1..U3)       ( 3)
//	V   Naming conventions         — naming_arch_test.go              ( 4)
//	W   PR-time / CI gates         — meta_arch_test.go (W5)           ( 1)
//	X   Channel-shape              — modern_go_arch_test.go (X1)      ( 1)
//	Y   Type safety                — type_safety_arch_test.go         ( 4)
//	                                                                  ---
//	                                                                  ~110
//
// Grand total: ~207 tests across 25 principle categories.
// P5 carries 3 layer-boundary tests preserved from the original 19.
//
// # Process discipline
//
// Every Accepted ADR carries either:
//
//  1. A `## Fitness function` section in which every named test exists
//     (a `*` pattern matches at least one), OR
//  2. The marker `**Fitness function:** convention-only — not
//     mechanically expressible` with a 1-2 sentence rationale.
//
// There is no grandfathered state (TestMeta_EveryAcceptedADRHasFitnessFunctionRef).
//
// # Strict gates (Task X5)
//
// Every gate fails on any finding: there is no ratchet, no known-findings
// file, no ceiling and no skip register. A gate the tree fails is fixed in
// the code. A gate run through runGate proves it bites against its
// negative fixture (testdata/negative/<Test>/, with want.txt and
// unwanted.txt) on every run. The rest are the fixture backlog:
// TestMeta_EveryFitnessFunctionHasNegativeFixture only checks that each
// TestArch_* has a fixture directory (a PLACEHOLDER.md stub counts) or an
// `arch-test:no-negative-fixture` marker; a stub proves nothing. An
// allowlist is a categorical relaxation with its rationale, recorded in
// KNOWN_VIOLATIONS.md and never grown to make a gate pass.
// TestArch_NoUnconditionalTSkip refuses a test that always skips. The one
// pending state left is the event-schema baseline, which Task X6 records
// (ADR 0082; KNOWN_VIOLATIONS.md).
//
// # Cited canon
//
//   - Ford / Parsons / Kua — Building Evolutionary Architectures (2017)
//   - Vernon — Implementing DDD; Khorikov — Unit Testing Principles ch. 11
//   - Cheney — "Accept interfaces, return structs"; Mat Ryer 2024
//   - ThreeDotsLabs Wild Workouts (canonical Go DDD reference)
//   - Brandur Leach — Crunchy Bridge (outbox / sqlc canon)
//   - Stripe / Auth0 / GitHub — URL design, idempotency, enumeration safety
//   - NIST 800-63B §5.2.2; RFC 9457; RFC 8693; OWASP API Top 10 (2023)
package architecture
