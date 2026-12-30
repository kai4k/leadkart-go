# TDL ledger: notifications

Rules in `domain/`, orchestration in `app/`, SQL in `adapters/`, wiring in `service/` (`NewApplication`, `NewEventHandlers`; the worker binds the query bridges as `Neighbours`).

| Test file (`internal/notifications/`) | Verdict | Reason / where the check is proven now |
|---|---|---|
| adapters/fixture_integration_test.go | keep | TestMain, shared pool, company seed |
| adapters/import_inbox_explain_integration_test.go | keep | the live inbox uses its partial index |
| adapters/notification_integration_test.go | keep, extended | added another-company isolation and missing row (sabotage-checked) |
| app/command/create_notification_test.go | keep, trimmed | kept replay dedup and another-recipient refusal (now dismiss too). Invalid category: `domain` `New_RejectsInvalid`. Read/dismiss/read-all flips: `domain` transitions, adapter `MarkReadAndMarkAll` and `ReadAllIsMarkReadOnEveryRow`, service component test |
| app/query/inbox_test.go | delete | queries. Dismissed default, include and state filter: adapter `InboxLeavesDismissedOutByDefault`. Page-size clamp: `common/pagination` `TestClampPageSize`. Recipient scope: component test. Target: `domain` `TestTargetOf` |
| domain/notification/notification_test.go | keep, trimmed | `TestFakeRepository_*` tested the fake: dedup, once-per-source, count and read-all are proven in adapters. The repeat-after-window rule stays as `TestRepeatsAfterTheWindow` |
| domain/notification/target_test.go | keep | domain rule |
| ports/http_test.go | keep | the port's own logic: cursor bound to the company, path id canonicalisation |
| ports/signed_in_elsewhere_integration_test.go | delete | database test in ports. Who is told: identity `signed_in_elsewhere_recipients_test` and `bridges/identity_bridges_test`; notice text, target, redelivery: `ports/subscribers/signed_in_elsewhere_test`; inbox route and delivery: service component test |
| ports/testmain_integration_test.go | delete | only served the deleted test |
| ports/subscribers/approvals_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/crm_follow_ups_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/email_change_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/exports_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/marketplace_alerts_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/member_handover_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/members_registered_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/mfa_notices_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/purchase_alerts_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/receivable_alerts_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/signed_in_elsewhere_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/sources_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/stock_alerts_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| ports/subscribers/subscribers_test.go | keep | subscriber's own logic on the in-memory repository, no database |
| service/component_test.go | new | event to inbox over HTTP: permission, recipient and company scope, read, dismiss, redelivery |
