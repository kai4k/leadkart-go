# TDL test ledger — documents (ADR 0062)

Paths are under `internal/documents/` unless they start with `host/`. One line per test file.

| File | Verdict | Reason / where the check is proven now |
|---|---|---|
| domain/file/file_test.go | keep | domain rules |
| domain/kind/registry_test.go | keep | domain rules: the registry of document kinds |
| domain/rendition/rendition_test.go | keep | domain rules |
| domain/sharelink/sharelink_test.go | keep | domain rules |
| app/command/create_share_link_test.go | keep | orchestration: upload waits for a decode slot |
| app/command/render_document_test.go | keep | orchestration: archive, renderer down, retry |
| app/command/revoke_share_link_test.go | keep | orchestration |
| app/command/upload_file_test.go | keep | orchestration: what is stored and refused |
| app/query/file_test.go | keep | orchestration and access |
| app/query/render_unarchived_test.go | keep | orchestration |
| app/query/shared_document_test.go | keep | orchestration: public link rules |
| app/printdoc/printdoc_test.go | keep | own logic |
| app/sources/sales_test.go | keep | own logic: what each sales document prints |
| app/sources/purchase_order_test.go | keep | own logic |
| adapters/main_integration_test.go | keep | TestMain and pool |
| adapters/file_repository_pg_integration_test.go | keep | our SQL: round trip, other tenant is not found |
| adapters/rendition_repository_pg_integration_test.go | keep | our SQL and the two-racers-one-rendition race |
| adapters/rendition_reads_explain_integration_test.go | keep | index use |
| adapters/share_link_repository_pg_integration_test.go | keep | our SQL |
| adapters/render_archive_integration_test.go | keep | real renderer and object lock (containers) |
| adapters/gotenberg_integration_test.go | keep | real renderer (container) |
| adapters/gotenberg_test.go | keep | our request and error handling |
| adapters/render/render_test.go | keep | our templates |
| adapters/render/funcs_test.go | keep | own logic |
| ports/http_test.go | keep | routes and OpenAPI drift |
| ports/scope_test.go | keep | own logic: lead scope per kind |
| ports/documents_http_test.go | keep | own logic: headers, refusals, out of scope |
| ports/share_links_http_test.go | keep | own logic: statuses and refusals |
| ports/files_http_test.go | new | 413 and 422 keep nothing; upload permission; oversized answer only on the upload route |
| ports/subscribers/prerender_test.go | keep | subscriber logic |
| service/component_test.go | new | logo upload/read, share link create/open/revoke, invoice prerender served with the renderer down |
| ports/testmain_integration_test.go | delete | no database tests left in ports |
| ports/documents_files_integration_test.go | delete | upload/read: component test; other company: file_repository adapter test and component test; 413, 422, permissions: ports/files_http_test.go; idempotent replay is platform glue |
| ports/documents_share_integration_test.go | delete | token not stored for replay: common/idempotency replay tests and `TestReplayFields_AShareLinkTokenIsNotStored`; out of scope: share_links_http_test and app tests; audit under impersonation and read-only operator are platform behaviour (audit middleware, authn scope_policy_test, arch scope classification) |
| ports/documents_shared_integration_test.go | delete | create/open/revoke: component test, shared_document_test, share_links_http_test; rate limit: host `TestPublicChain_EachAddressLimitedRouteAdmitsExactlyItsOwnBurst`; token kept out of logs and spans: common/httpmw/path_secret_test and host/served_handler_test.go |
| ports/documents_render_integration_test.go | delete | archive served with renderer down and 503 with Retry-After: app/command/render_document_test, ports/documents_http_test, component test |
| ports/documents_purchase_integration_test.go | move | host/documents_wired_integration_test.go (real bridges across modules) |
| ports/documents_sales_integration_test.go | move, merged | host/documents_wired_integration_test.go |

Gap, unchanged from before: `ListBySource` tenant isolation is not asserted in the share link adapter test.
