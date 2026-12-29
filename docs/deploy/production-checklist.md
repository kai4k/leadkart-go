# Production deployment checklist

One page. Read it before every production deploy and keep it next to
`docker/compose.prod.yml` and `docker/.env.example`. It is a checklist, not a
runbook (those are in [docs/runbooks](../runbooks/README.md)). Every item names the setting, why it
matters and how to check it.

## Launch gate (BLOCKING: do not launch without it)

**L1. The edge limit on the BFF's sign-in surface.** Owner decision 2026-11-29 ("Edge
guard at launch", review PSR-I1): the app has no per-address or per-network share on
sign-in, so the edge is the ONLY bound against a platform-wide sign-in flood. One host
sending sign-ins for made-up emails fills the process-wide password pool (about 300
checks a second per api instance; 503 for everyone once about 600 are queued), and
nothing in Go or the BFF stops it (ADR 0068 D11 addendum 2, "the numbers of that risk").
Launch is blocked until every box below is ticked.

*Where.* On the ingress or WAF in front of the **web (BFF) origin**, the public one. A
browser never calls Go's `/api/v1/auth/*` (the BFF proxy refuses `v1/auth/login` and
`v1/auth/refresh`). **Never** put an address limit between the BFF and Go: Go sees only
the BFF's address, so such a rule limits everyone together. Count by the client's real
address (the edge is the first hop; item 7's `ADDRESS_HEADER` / `XFF_DEPTH` must agree).

*The requests to cover* (review PSR-I2; the web paths of leadkart-web):

| What | Browser request (web origin) | Go call the BFF makes |
|---|---|---|
| Sign-in | `POST /signin` | `POST /api/v1/auth/login` |
| Sign-in second step | `POST /signin/verify`, `POST /signin/setup` | the code check of the sign-in |
| First sign-in password change | `POST /must-change-password` | `POST /api/v1/auth/change-password` |
| Change password (signed in) | `POST /settings/account/security?/changePassword` | `POST /api/v1/auth/change-password` |
| Refresh | **any** request (page or `/api/*`) that carries an `lk_refresh` cookie and no live access cookie: `hooks.server.ts` refreshes before the request runs, the proxy once more on a Go 401. Anyone can set any `lk_refresh` value, so a refresh flood rides arbitrary paths. | `POST /api/v1/auth/refresh` |

*What the edge of this repo does* (`docker/caddy/Caddyfile`, proven in CI by
`scripts/ops/edge-test.sh`): R1, R3, R4 and R6 at these numbers, the sign-in second step counted
with `POST /signin`, `POST /api/v1/auth/change-password` (the web's API proxy) counted with the
password changes, share-link tokens kept out of the logs, and a burst limit of **50** (not 21) in 10 seconds so that 40 reps pass. Over a
limit the answer is 429 with `Retry-After`: there is **no bot challenge and no 10-minute block**, so
those parts of R1 and R5 stay open until the owner accepts that or puts a WAF in front. After the
first deploy run `scripts/ops/edge-proof.sh https://<host>`. Publish no AAAA record: the compose
network has no IPv6, so every IPv6 client would share one address.

*The rules* (minimums; tune them from the monitoring below, never below what an office
needs: 40 reps behind one address signing in in the same minute must pass untouched):

- [ ] **R1 sign-in rate.** `POST /signin`: at most 60 requests a minute per source (an
  IPv4 address, an IPv6 `/64`); above that a managed bot challenge (not a block); above
  300 a minute, block for 10 minutes.
- **R2 (retired, ADR 0078).** There is no anonymous password-reset surface any more: an
  admin resets a forgotten password from inside the app. Nothing to configure.
- [ ] **R3 password-change rate.** `POST /must-change-password` and
  `POST /settings/account/security`: at most 20 a minute per source; above that the
  challenge.
- [ ] **R4 IPv6 networks.** R1 and R3 also per IPv6 `/48`, at 10 times the per-source
  number (one `/48` is 65,536 `/64`s).
- [ ] **R5 burst challenge.** A source sending more than 20 of the R1 and R3 requests in 10
  seconds gets the challenge on those paths for 10 minutes.
- [ ] **R6 general request rate** (the refresh flood, which has no path of its own): at
  most 600 requests a minute per source across the whole web origin; above that the
  challenge. Each forged refresh costs Go one SHA-256 of at most 128 bytes and one
  indexed lookup (a longer token is refused unhashed).
- [ ] **Proven before launch:** from one test address, the 61st `POST /signin` within a
  minute is challenged; 40 parallel sign-ins of distinct accounts from one address all
  pass (the shape of `TestHTTP_Login_FortyAtOnceFromOneAddress`); a burst of 21 in 10 s is
  challenged.
- [ ] **Alerts wired:** the `leadkart.identity.argon2.*` rows and the edge's
  challenge and block rates (see "Alerts to configure").

## No email is sent (ADR 0078)

LeadKart sends no email: there is no mail provider to configure and no outbound mail to
allow. A member who forgot their password asks their company admin, who resets it in the
app (`POST /users/{userId}/password-resets`, Administrator tier only: a temporary password
shown once, valid for 24 hours, a forced change at the next sign-in, every session ended);
a company owner or a super-admin member asks LeadKart staff (`platform.users.manage`). A
sign-in email changes by an admin's edit or an approved request; the member is told in
their inbox, and the deciders of a request in theirs.

- [ ] **Support knows the path.** LeadKart staff who hold `platform.users.manage` know how to
  reset an owner's password and decide the email-change requests in the platform queue
  (`GET /platform/email-change-requests`), and confirm who is asking before they do (the
  temporary password is read out of band; never send it by email or chat in clear).
- [ ] **The admin reset limit** (`LEADKART_RATE_LIMIT__ADMIN_PASSWORD_RESET__PER_MINUTE`,
  default 0.2, and `__BURST`, default 5) is per ACTING person; raise it only for a company
  that onboards many members at once. Pending the owner's confirmation (ADR 0069 item 64).
- [ ] **The temporary password's lifetime** (`LEADKART_IDENTITY__TEMPORARY_PASSWORD_TTL`,
  default `24h`, at most `168h`) applies to EVERY password the admin side issues: a reset, a
  reactivation, and every initial password (`POST /users`, `POST /tenants`, a brand-new person's
  too; re-review 2 RR2-M6). After it the sign-in answers `temporary_password_expired`, a
  must-change session ends at its next refresh, and the admin resets again. Tell admins the
  password they type for a new member works for 24 hours. Pending the owner's confirmation
  (ADR 0069 item 64).
- [ ] **The email-change limit** (`LEADKART_RATE_LIMIT__EMAIL_CHANGE__PER_MINUTE`, default 1,
  and `__BURST`, default 5) is per ACTING person, on a member's own requests and on an admin's
  or staff's email edits; it keeps `email_taken` from being an unlimited address oracle.
  Pending the owner's confirmation (ADR 0069 item 64).
- [ ] **The add-member limit** (`LEADKART_RATE_LIMIT__CREATE_USER__PER_MINUTE`, default 2, and
  `__BURST`, default 20) is per ACTING person on `POST /users`, whose
  `409 user_already_member` names a used address (re-review 2 OOS-C);
  raise the burst for a company onboarding a large team at once. Pending the owner's
  confirmation (ADR 0069 item 64).
- [ ] **The bulk-activation limit** (`LEADKART_RATE_LIMIT__USER_ACTIVATION__PER_MINUTE`, default
  1, and `__BURST`, default 20) is per ACTING person on `POST /users/activations`; one call
  activates up to 50 members (each a temporary password), so the burst is 1,000 people. Pending
  the owner's confirmation (ADR 0079).
- [ ] **The company-choice limit** (`LEADKART_RATE_LIMIT__COMPANY_CHOICE__PER_MINUTE`, default
  10, and `__BURST`, default 10) is per PERSON on `POST /auth/login/companies` and
  `POST /auth/login/company`, keyed by the verified company-choice token's subject (a person
  Active in several companies picks one at sign-in), and on `POST /auth/company-switches`,
  keyed by the signed-in person (who moves their session to another of their companies). Pending the owner's confirmation (ADR 0079).
- [ ] **`LEADKART_SUPERADMIN__EMAIL` follows the SuperAdmin's email.** `cmd/bootstrap`
  attaches an existing person only when that person already is the platform SuperAdmin; if
  the SuperAdmin's sign-in email was changed and the variable still names the old address
  (now perhaps a company member's), bootstrap refuses with an error naming the variable and
  writes nothing (re-review 2 RR2-I1). Update the variable when the SuperAdmin's email changes.
  Bootstrap adopts only a SuperAdmin who can sign in: an active person, not globally
  suspended, with an active platform membership and an active SuperAdmin role. Any other is
  refused (bootstrap never restores access: lift the suspension or reactivate the membership
  or role through the API; no API reactivates an inactive person, so for that case set
  `LEADKART_SUPERADMIN__EMAIL` to a new address), and the address is compared
  as the API stores it, trimmed and in lower case (re-review 3 N2).
- [ ] **Two super users.** Staff sign in with email and password (`STAFF_MFA=optional`, ADR 0088). A person who holds an
  authenticator, or everyone under `required`, can lose it and is reset by another super user only. Before launch give a
  second person the SuperAdmin role (ADR 0088).
- [ ] **The way back for a sole super user is known and tried.** `cmd/mfa-reset --email … --reason …`,
  run on the server, resets one person's second factor and nothing else (never a password; audit row
  `mfa_reset.factor_reset`, no actor): `docs/runbooks/locked-out-super-user.md`. Run it once
  against staging before launch, with the runbook's own commands.

## Before the deploy
- [ ] **Documents bucket (ADR 0091).** An S3 bucket in an Indian region, created with Object Lock enabled, default retention in compliance mode of at
    least 8 years, versioning on and server-side encryption on. The application's key may only `s3:PutObject`, `s3:GetObject`,
    `s3:GetObjectLockConfiguration` and `s3:GetBucketObjectLockConfiguration` on it. Set `LEADKART_OBJECT_STORE__*` for both `api` and `worker`
    (`docker/.env.example` lists them). In production both refuse to start when the retention is missing or shorter. Compliance retention cannot be
    shortened afterwards, so try the setup in a staging bucket with no default retention first.
- [ ] **Exports bucket (ADR 0094).** A second bucket in the same region, **without** Object Lock or versioning, server-side encryption on, and a
    lifecycle rule that expires objects after 1 day. The same key may `s3:PutObject` and `s3:GetObject` on it. Set
    `LEADKART_OBJECT_STORE__EXPORTS_BUCKET` for both `api` and `worker`.


1. **Deploy order: `migrate`, then the worker, then the api.** `compose.prod.yml`
   makes both `api` and `worker` wait for `migrate` (`depends_on: migrate:
   service_completed_successfully`); when deploying by hand, never start a new api or
   worker against an old schema, and start the worker before the api so the first rows
   the new api writes to the outbox (stamp evictions, family revocations, the tenant
   suspension cascade) find a consumer. The api, worker, migrate and
   caddy images are all pulled by one `LEADKART_RELEASE` tag: `.github/workflows/release.yml`
   builds, signs and publishes the four together, and
   `TestArch_ProdComposeImagesAreReleased` fails when the compose file pulls an image
   the release does not build.

   *May the OLD api keep running while `migrate` runs?* For migrations 20261120000004,
   `...05` and `...06` yes: they only add a table and columns with defaults
   (`persons.password_reset_failed_attempts integer NOT NULL DEFAULT 0`, dropped again by
   `20261203020001` with the emailed reset,
   `refresh_tokens.grace_replays smallint NOT NULL DEFAULT 0`,
   `refresh_tokens.consumed_client_binding text NULL`), which the old statements never
   name, so old inserts and updates keep working (read from the SQL; not run against an
   old binary). NOT for this release as a whole: `20261119000001_identity_role_tiers`
   rewrites role levels and permission sets of existing tenants under the old api, and
   `20261120000002` repairs self-managed memberships and adds a CHECK. Treat the old api as unsafe once
   `migrate` has started: stop it first (a short outage) or accept that it serves stale
   role data until it is replaced. Each of 05 and 06 sets `lock_timeout = 5s`: if a busy
   table makes `migrate` fail with a lock timeout, nothing was applied from that file,
   re-run it in a quieter minute.
2. **`LEADKART_ENV=production`** on api and worker. The api then refuses to start on
   a missing trusted-proxy decision, a missing lockout key, a weak or placeholder
   secret, or a database role that is an owner or a superuser. The privilege check
   itself (`pg.VerifyApplicationPrivileges`) runs for the api AND the worker in EVERY
   environment, not only production: a role that LACKS a privilege stops both at boot
   everywhere; only "the role is an owner / superuser / BYPASSRLS" is an error in
   production and a logged warning elsewhere. See "The application role" below.
3. **`LEADKART_HTTP__TRUSTED_PROXIES`** = the BFF's exact address as a `/32`
   (`a.b.c.d/32`; `/128` for IPv6), or `none` when the api is directly exposed.
   Production refuses any range wider than one host unless the list also carries the
   explicit token `allow-wide-range` (for a dedicated subnet only the BFF lives in:
   `10.0.4.0/28,allow-wide-range`); the token widens nothing else, so the private-range
   and `/8` bounds still apply. Signed-in traffic is limited per member
   (ADR 0076 N-7), so an office behind one address does not share a bucket, but
   anonymous and credential routes still key on this address. **Never
   `172.16.0.0/12`**: that range trusts every Docker network on the host and anything
   that reaches the published port, and a client inside a trusted range chooses its
   own rate-limit bucket by sending `X-Forwarded-For`.
4. **`LEADKART_IDENTITY__LOCKOUT_KEY`** = `openssl rand -base64 32`, different from
   the JWT key. Required in production. Rotating it restarts the phantom failed-login
   counters and opens a short 423-versus-401 window, so rotate deliberately.
   **`LEADKART_PAGINATION__CURSOR_KEYS`** = `<id>:$(openssl rand -base64 32)`, comma separated, the
   front key first. Required in staging and production (the api refuses to start without it): every list
   cursor is sealed under it, so a cursor that stands on a row the caller may not see discloses nothing
   (ADR 0089 §3). Rotate by putting a new key in front and keeping the old one until its cursors are
   stale; a cursor that no longer opens answers `400 invalid_cursor` and the web restarts the list.
5. **The worker is deployed and healthy.** It is part of `compose.prod.yml`
   (`worker`, image `WORKER_IMAGE` = `$IMAGE_REGISTRY/leadkart-go-worker:$LEADKART_RELEASE`, health
   check `/worker -healthcheck`). Without it: no outbox row is delivered (stamp-cache
   and family-revocation backstops, cascades, audit, inbox notifications, **the tenant-suspension
   revocation of live sessions**) and the phantom failed-login table is never purged.
   Its admin listener (`/alive`, probed by the health check) is
   **`LEADKART_LISTEN__WORKER_ADMIN`** (default `:9091`; the compose file and the
   image set it): it is distinct from the api's `LEADKART_LISTEN__ADMIN` (`:9090`),
   must not be published outside the host, and the probe reads the same variable, so
   changing one without the other makes the container unhealthy.
6. **`GOMEMLIMIT`** (900MiB for the 1 GiB api container; set in `compose.prod.yml`;
   the 512 MiB worker has 450MiB, override with `WORKER_GOMEMLIMIT`).
   Raise `LEADKART_ARGON2__MAX_CONCURRENT` only together with the container limit and
   `GOMEMLIMIT` (16 slots hold about 312 MiB of live Argon2 memory, and the collector
   needs headroom).
7. **On the BFF** (leadkart-web): `ADDRESS_HEADER` and `XFF_DEPTH` must equal, and
   never exceed, the number of proxies in front of the BFF. A larger depth lets a
   client choose the address the api sees. Also on the BFF: `ORIGIN` and
   `PUBLIC_SITE_URL` must both be set to the public `https://` origin (no path, no
   trailing slash). With `ORIGIN` unset the BFF falls back to the request's `Host`
   header; with `PUBLIC_SITE_URL` unset link previews carry no absolute image.

8. **Rotating the JWT signing key signs out some people: do it off-peak.** The
    refresh grace window (item below) derives its successor token from the signing key;
    after a rotation a token that was consumed less than the grace window ago and is
    presented again (a lost response, a second tab) no longer matches, is treated as
    reuse, and its session is revoked: that person signs in again. Everything else
    is refused too: `compose.prod.yml` passes no previous keys, so every access token
   issued under the old key stops working at once ([key rotation](../runbooks/key-rotation.md)).
9. **`LEADKART_REFRESH__GRACE_WINDOW`** (default 30s, at most 120s, 0 = strict
    rotation). A just-rotated refresh token may be presented again for this long, and
    only by the SAME client that rotated it (the client address the rate limiters use:
    it needs item 3 and item 7 right; with an untrusted or missing `X-Forwarded-For`
    every user shares one client key and the binding proves nothing), at most 3 times.
    A client whose address changes inside the window between a lost response and its
    retry (a phone switching networks) is treated as reuse and signed out: that is the
    price of the binding.

- [ ] **Autovacuum on `platform.unverified_contacts` (the supply console's list).** Every walk of the contact list is an index-only scan
    (its indexes INCLUDE what the filters and the cursor read), and the planner prices an index-only scan from the visibility map. On a table
    whose pages are not all-visible (right after a bulk load, the supply imports included) it plans a small slice (a small city, a rare name, a
    number's holders) as a bitmap scan and a Sort of the whole slice, and may read many times the 1,000-row scan budget
    (`TestContactListStatements_WalkTheirIndexOnATableNeverVacuumed` shows it). Autovacuum must stay on (no table-level override
    switches it off) and run soon after a load: set `autovacuum_vacuum_insert_scale_factor = 0.02` and `autovacuum_vacuum_scale_factor = 0.05` on the
    table (`ALTER TABLE platform.unverified_contacts SET (...)`; this repo sets no per-table autovacuum option in a migration, so it is a deploy setting) and run
    `VACUUM (ANALYZE) platform.unverified_contacts` by hand at the end of every contact import. Check: `SELECT last_autovacuum,
    n_dead_tup, n_ins_since_vacuum FROM pg_stat_user_tables WHERE relname = 'unverified_contacts'` stays recent, and
    `relallvisible / relpages` of `pg_class` stays near 1.

## The application role

`leadkart_app` is the runtime role of the api and the worker (non-owner, row-level
security applies to it). Migration `20260606000001_application_role_grants` GRANTs it
its privileges, but it is a **no-op when the role does not exist yet**: goose then
records it as applied and **will not run it again**, and `migrate up` re-applies only
River's own grants. So on a managed Postgres, or any database that was migrated before
the role was created, the api and the worker refuse to boot with
`database role "leadkart_app" lacks ...`.

*Prevent it.* As the database owner (a superuser or the provisioning role), before the
FIRST `migrate up`:

```sql
CREATE ROLE leadkart_app WITH LOGIN NOSUPERUSER NOINHERIT NOCREATEROLE NOCREATEDB PASSWORD '<from the secrets store>';
```

and run **every** migration as the same owner role (`POSTGRES_OWNER`): default privileges
bind to the role that ran the migration, so tables created later by a different owner
would not be granted to `leadkart_app`.

*Repair it* (the role was created late, or two owners migrated). As the owner role that
ran the migrations, apply the Up block of the grants migration by hand, of each later
module grants migration (a module added after it carries its own, today
`20261123000004_companysettings_grants`, `20261130060002_purchase_grants`, which also
keeps the packing-material ledger append-only, `20261207020003_imports_grants`, which also
keeps the import log undeleted and its chunk ledger append-only, `20261230010002_documents_grants`, which keeps the uploaded files and renditions append-only and the share links undeleted, `20261231900012_people_grants`, which grants no DELETE at all, and `20261231700002_exports_grants`) **and of each later migration that takes a
privilege away again** (`20261125000003_audit_log_is_kept_forever`: no DELETE on the
audit trail; `20261125000004_dead_letter_replay`: no UPDATE or DELETE on the dead letters
and their replays; `20261126100013_history_tables_append_only`: no UPDATE or DELETE on the
reporting-line, task and reminder assignment histories; `20261130070002_backlog_history_tables_append_only`:
no UPDATE or DELETE on the sales-target history; `20261203010005_purchase_bill_receipts_write_once`: no UPDATE or
DELETE on the bill-to-receipt links; `20261203020005_identity_email_change_requests_kept`: no DELETE on
the email-change requests; `20261210030002_imports_inbox_grants`: no UPDATE or DELETE on the source-key
ledger, no DELETE on the Import inbox; `20261210040003_opening_balances_kept`: no UPDATE or DELETE on the
opening receivables, no DELETE on the opening payables; `20261211000003_identity_membership_logins_kept`: no DELETE on the logins; `20261212060002_imports_claimed_keys_grants`: no UPDATE or DELETE on the claimed keys; `20261212090006_inventory_stock_requests_grants`: no UPDATE or DELETE on the stock requests; `20261214210002_opening_bill_number_fill`: UPDATE back on the opening receivables, held to filling a bill's missing number by its trigger; `20261215000002_purchase_credit_applications_kept`: no UPDATE or DELETE on the credit applications; `20261217010002_orders_receipts_and_credit_applications_kept`: no DELETE on the customer receipts, no UPDATE or DELETE on the customer credit applications, the advance refunds or the order cancel settlements; `20261217010007_orders_token_answers`: the orders' answers to token receipts, re-created if missing, no UPDATE or DELETE on them; `20261217010011_dispatch_order_records_kept`: Dispatch's record of orders cancelled before their note existed, re-created if missing, no UPDATE or DELETE on it, and no DELETE on the orders' reopen record; `20261217010013_orders_receipt_order_effects_kept`: no UPDATE or DELETE on the recorded order steps of receipt cancels; `20261220020004_identity_impersonation_sessions_kept`: no DELETE on the impersonation sessions; `20261220020006_identity_mfa_kept`: no DELETE on the MFA factors or recovery codes; `20261225010002_crm_lead_notes_kept`: no UPDATE or DELETE on the notes on a lead; `20261226010001_platform_lead_accounts`: the lead accounts and their ledger, re-created if missing, no DELETE on the accounts, the leads or their purchases, no UPDATE or DELETE on the ledger; `20261226010008_platform_do_not_contact_register`: the do-not-contact register, no DELETE on it; `20261226010009_platform_records_kept`: no DELETE on the supply contacts, the verification calls or the lead tiers, no UPDATE on the verification calls; `20261227010006_orders_receipt_effect_dismissals_kept`: no UPDATE or DELETE on the dismissals of failed order steps; `20261229010002_crm_lead_purchase_links_kept`: no UPDATE or DELETE on the purchases attached to a lead; `20261229010005_platform_contact_uploads_kept`: no DELETE on the bulk contact uploads; `20261229030003_orders_order_batch_allocations`: the orders' batch allocations, re-created if missing, no DELETE on them; `20261230010005_documents_lane_tables_kept`: no DELETE on the company drug licences or the document settings; `20261231900004_platform_lead_discount_rule_kept`: no DELETE on the lead discount rule; `20261231900006_dispatch_order_invoices`: Dispatch's record of each order's invoice, re-created if missing, no UPDATE or DELETE on it; `20261231900007_orders_schemes`: the orders' free quantity schemes, re-created if missing, no DELETE on them and no UPDATE or DELETE on their customer lists; `20261231900009_inventory_stock_change_requests_grants`: no DELETE on the stock change requests; `20261231900031_inventory_stock_counts_grants`: no DELETE on the stock counts or their lines; `20261231900203_platform_tenant_customer_phones`: each company's customers' phones, re-created if missing, no DELETE on them; `20261231900301_people_sign_ins_kept`: no UPDATE on the sign-in log; `20261231900303_people_leave_entries_kept`: no UPDATE or DELETE on the leave balance entries, no DELETE on the leave types, accounts or requests; `20261231900402_crm_lead_contacts_licences_kept`: no DELETE on a lead's contacts or licences), then run `migrate up` once more for River's grants. The base grants hand the
role DELETE on every table; skipping the later two leaves it on the audit trail, and the
api and the worker refuse to boot (`holds DELETE on table common.audit_log_entry, which
is append-only`). Each block is idempotent:

```bash
for f in migrations/20260606000001_application_role_grants.sql migrations/20261123000004_companysettings_grants.sql \
         migrations/20261130060002_purchase_grants.sql migrations/20261207020003_imports_grants.sql \
         migrations/20261230010002_documents_grants.sql migrations/20261231700002_exports_grants.sql migrations/20261231900012_people_grants.sql \
         migrations/20261231900201_analytics_grants.sql migrations/20261231900801_home_grants.sql \
         migrations/20261125000003_audit_log_is_kept_forever.sql migrations/20261125000004_dead_letter_replay.sql \
         migrations/20261126100013_history_tables_append_only.sql \
         migrations/20261130070002_backlog_history_tables_append_only.sql \
         migrations/20261203010005_purchase_bill_receipts_write_once.sql \
         migrations/20261203020005_identity_email_change_requests_kept.sql \
         migrations/20261210030002_imports_inbox_grants.sql \
         migrations/20261210040003_opening_balances_kept.sql \
         migrations/20261211000003_identity_membership_logins_kept.sql \
         migrations/20261212060002_imports_claimed_keys_grants.sql \
         migrations/20261212090006_inventory_stock_requests_grants.sql \
         migrations/20261214210002_opening_bill_number_fill.sql \
         migrations/20261215000002_purchase_credit_applications_kept.sql \
         migrations/20261217010002_orders_receipts_and_credit_applications_kept.sql \
         migrations/20261217010007_orders_token_answers.sql \
         migrations/20261217010011_dispatch_order_records_kept.sql \
         migrations/20261217010013_orders_receipt_order_effects_kept.sql \
         migrations/20261220020004_identity_impersonation_sessions_kept.sql \
         migrations/20261220020006_identity_mfa_kept.sql \
         migrations/20261225010002_crm_lead_notes_kept.sql \
         migrations/20261226010001_platform_lead_accounts.sql \
         migrations/20261226010008_platform_do_not_contact_register.sql \
         migrations/20261226010009_platform_records_kept.sql \
         migrations/20261227010006_orders_receipt_effect_dismissals_kept.sql \
         migrations/20261229010002_crm_lead_purchase_links_kept.sql \
         migrations/20261229010005_platform_contact_uploads_kept.sql \
         migrations/20261229030003_orders_order_batch_allocations.sql \
         migrations/20261230010005_documents_lane_tables_kept.sql \
         migrations/20261231900004_platform_lead_discount_rule_kept.sql \
         migrations/20261231900006_dispatch_order_invoices.sql \
         migrations/20261231900007_orders_schemes.sql \
         migrations/20261231900009_inventory_stock_change_requests_grants.sql \
         migrations/20261231900031_inventory_stock_counts_grants.sql \
         migrations/20261231900203_platform_tenant_customer_phones.sql \
         migrations/20261231900301_people_sign_ins_kept.sql \
         migrations/20261231900303_people_leave_entries_kept.sql \
         migrations/20261231900402_crm_lead_contacts_licences_kept.sql \
         migrations/20261231900501_people_daily_reports_kept.sql \
         migrations/20261231900503_tasks_series.sql \
         migrations/20261231900507_identity_employee_documents_kept.sql; do
  sed -n '/^-- +goose Up/,/^-- +goose Down/p' "$f" | psql -v ON_ERROR_STOP=1 "$OWNER_DATABASE_URL"
done
```

(the goose markers are SQL comments, so `psql` reads the block as is; the migrations
directory is in the repository at the release tag, the `migrate` image has no shell or
`psql`). Re-run `docker compose ... up -d api worker`: the boot check passes.

## After the deploy

10. **The request log's `client_ip` shows public addresses**, not the BFF's or a Docker
   address. If every line shows one private address, items 3 and 7 are wrong and all
   users share one rate-limit bucket per credential route.
11. `GET /health` on the admin listener (`:9090`) and the worker's `/alive` (`:9091`)
   answer 200; `docker compose ps` shows api and worker healthy.
12. A test login and a test change-password succeed; the old access token then answers
    401 `stale_token` at once (stamp eviction, ADR 0068 D12). If the counter
    `leadkart.identity.stamp_evict_failures` rises, the cache is unreachable and old
    tokens live up to 30 s.
13. **Verify a suspended company cannot sign in.** With a throwaway tenant and member:
    suspend the tenant (`POST /api/v1/tenants/{id}/suspend`); the member's login with the
    right password answers 403 `tenant_suspended` (a wrong password: 401
    `invalid_credentials`), a refresh of an older session answers 401 `refresh_rejected`
    with reason `tenant_suspended`; reactivate (`POST /api/v1/tenants/{id}/activate`) and
    the login works again. Access tokens already issued live up to 600 s.
    (Only an active company's members sign in, owner ruling 2026-11-21. A company is never
    deleted: it is pending, active or suspended, ADR 0071.)
    Registering a tenant creates it ACTIVE, so its first admin signs in at once.
14. **Verify a suspended person cannot sign in.** With a throwaway account: global-suspend
    it (`POST /api/v1/platform/persons/{id}/global-suspend`), then log in with the right
    password (expect 401 `invalid_credentials`, the same answer as a wrong password),
    refresh an older session (401), and lift the suspension (the login works again).
15. **Remove old images**, or each release stays on the disk. Keep the release now running and the
    one before it, which a rollback needs (`docs/runbooks/worker-down.md`). Set the four tags and
    `IMAGE_REGISTRY` by hand; the command stops if one is missing.

    ```sh
    keep="${LEADKART_RELEASE:?}|${PREVIOUS_LEADKART_RELEASE:?}|${WEB_RELEASE:?}|${PREVIOUS_WEB_RELEASE:?}"
    docker image ls --filter "reference=${IMAGE_REGISTRY:?}/leadkart-*" --format '{{.Repository}}:{{.Tag}}' |
      grep -vE ":($keep)$" | xargs -r docker rmi
    docker image prune -f
    ```

## Residual risks accepted

These are known, plain-language limits of this release. None is a bug to fix before the deploy; each is a conscious acceptance (several are pending the owner, ADR 0069).

- **A misconfigured proxy puts everyone in one rate-limit bucket.** Per-client limits, the failed-login lockout and the refresh grace binding all key on the client address the api derives from `X-Forwarded-For`. If `LEADKART_HTTP__TRUSTED_PROXIES` or the BFF's `XFF_DEPTH` is wrong, every user shares one key: the limits throttle everybody together and the grace binding proves nothing (items 3, 7, 10).
- **Grace-window takeover from behind the victim's NAT.** The refresh grace replay (30 s, at most 3 times) is bound to the client ADDRESS, so someone who holds a just-rotated token AND sits behind the same public address as its owner (one office, one carrier NAT) can still replay it inside the window.
- **Sessions last up to 14 days** from login (the absolute lifetime), refreshed or not; the idle timeout (24 h, the owner's ruling of 2026-11-21) ends a session unused for that long sooner.
- **On deploy, sessions older than 14 days end and flagged accounts must change their password.** The absolute lifetime counts from each family's creation, so every family created more than 14 days ago is refused at its next refresh (`session_expired`), and every person still flagged `must_change_password` is forced to change it at the next sign-in (owner decision (a) in ADR 0069).
- **On deploy, every `pending` company becomes `active`.** Only an active company's members sign in (the owner's ruling of 2026-11-21), and registration created every company `pending` until now, so migration `20261121000002_identity_pending_tenants_active` activates them (one audit row each; `activated_at` is the deploy time). Without it every company registered before the deploy would be locked out. A company registered after the deploy is created active. A `suspended` company is left as it is: its members cannot sign in until an operator reactivates it.
- **Session values of this release** (owner rulings of 2026-11-21): idle timeout 24 h (`LEADKART_REFRESH__SLIDING_TTL`, was 2 h), absolute lifetime 14 days (`LEADKART_REFRESH__ABSOLUTE_TTL`), default password policy 8 characters with upper, lower, digit and symbol (was 12; tenants that stored their own policy keep it).
- **A security stamp can be 30 s stale.** An old access token dies at once when Redis is reachable (the api evicts the cached stamp after the commit); with the cache unreachable it lives up to 30 s.
- **Rotating the JWT signing key signs some people out** (item 8: the grace successor derives from it), and access tokens issued before a **tenant suspension live up to 600 s**.
- **Someone who holds a CONSUMED refresh token can force a sign-out.** Presenting a consumed token revokes the whole family (reuse detection): a stolen old token can end the owner's session. That is the price of detecting theft.
- **Residual timing differences between login branches** (a right password is distinguishable by design; one branch writes an extra row) are below database jitter next to the Argon2 time (ADR 0068 D12).
- **Sign-in has no per-address bound in the app (owner decision 2026-11-29).** One host sending sign-ins for made-up emails can fill the password pool (about 300 checks a second per api instance; every sign-in answers 503 once about 600 are queued) until the edge rules of L1 stop it; password spraying (one password against many accounts) is bounded only by that pool, the per-person lockout (10 tries, 15 minutes) and the breached-password block (ADR 0068 D11 addendum 2).
- **Anyone can lock one person's sign-in.** Ten wrong passwords lock any known account for 15 minutes. Known and unknown emails answer the same.
- **No self-service recovery (ADR 0078).** No email is sent, so a member who forgot their password waits for their admin, and an owner waits for LeadKart support. The temporary password is shown once to the admin, who hands it over out of band: whoever reads it can sign in once, and must change it at once.

## Alerts to configure

| Signal | Meaning | Alert when |
|---|---|---|
| `leadkart.http.trusted_proxy_header_unusable` (counter) | a trusted proxy sent no usable `X-Forwarded-For`: its users share a bucket | rate > 0 for 5 minutes |
| `leadkart.http.account_limit_capped` (counter; `http.request.method`, `http.route`) | the per-person map of sign-in is full, so new people pass on unmetered by that tier (only the account lockout and the Argon2 gate count them); a key-flooding attack is likely. The api also logs a WARN naming the route at most once a minute | rate > 0 for 5 minutes |
| `leadkart.outbox.oldest_unacked_age_seconds` (gauge) | age of the oldest outbox row the worker has not acknowledged | above 300 for 5 minutes (a dead or wedged worker; the api also logs a WARN at boot) |
| `leadkart.identity.login_phantom_failures.rows` (gauge) | rows in the phantom failed-login table | still growing for 30 minutes, or above 100,000 (the purge job is not running) |
| River job failures (`river_job` with state `discarded`, or the worker's job error log) | background jobs failing, `identity.login_phantom_purge` included | any discarded job |
| `leadkart.identity.argon2.busy` (counter; `class` = anonymous / authenticated) | password checks refused with `503 service_busy`: the pool stayed full for the 2 s queue timeout, or one person's line of 8 was full. The launch gate's main signal (L1) | rate > 0 for 5 minutes, or above 1% of sign-ins; page at once when `class=authenticated` rises (signed-in work keeps 4 slots, so that means the pool itself is too small) |
| `leadkart.identity.argon2.waiting` (gauge) | checks queued for a slot or in a person's line right now (the queue depth) | above 12 (a full anonymous pool's worth) for 1 minute: a sign-in flood or a shift start larger than the pool |
| `leadkart.identity.argon2.in_use` (gauge) | Argon2id slots held right now, out of `MAX_CONCURRENT` | at `MAX_CONCURRENT` for 1 minute (saturated; read with `waiting`) |
| The edge's challenge and block counts for R1 to R6 (the WAF's own metrics) | sources over the launch-gate rules | any block on R1 for 5 minutes; challenges on R1 rising together with `argon2.waiting` (a flood the rules are not catching: tighten them) |

## Configuration reference (password work)

| Variable | Default | Range |
|---|---|---|
| `LEADKART_ARGON2__MAX_CONCURRENT` | 16 | 1..64 |
| `LEADKART_ARGON2__QUEUE_TIMEOUT` | 2s | 100ms..30s |
| `LEADKART_ARGON2__MAX_PER_PERSON` | 1 (checks one person, keyed by the sign-in's canonical email, has running; up to 8 more of theirs wait, a fixed bound in code; nothing is bounded per address) | 1..MAX_CONCURRENT |
| `LEADKART_ARGON2__RESERVED_AUTHENTICATED` | 4 | 0..MAX_CONCURRENT-1 |
| `LEADKART_IDENTITY__LOCKOUT_KEY` | none (required in production) | base64, at least 32 bytes |
| `LEADKART_REFRESH__GRACE_WINDOW` | 30s | 0 (strict rotation) .. 120s, below `SLIDING_TTL` |
| `LEADKART_REFRESH__ABSOLUTE_TTL` | 336h (14 days; a session ends this long after its login) | above `SLIDING_TTL`, at most 336h (startup fails above it) |
| `LEADKART_REFRESH__SLIDING_TTL` | 24h: the IDLE timeout (a session unused for this long ends, 401 `session_expired`; a rotation renews it, never past `ABSOLUTE_TTL`). The owner's ruling of 2026-11-21 (it was 2h) | above `GRACE_WINDOW`, below `ABSOLUTE_TTL` |
| `GOMEMLIMIT` | 900MiB (compose) | Go runtime setting |

**Customers behind one NAT address (an office, a carrier-grade NAT).** The two anonymous credential routes are limited PER PERSON, never per address (owner decision 2026-11-29, ADR 0068 D11 addendum 2): login 6 per minute, burst 12 per person; refresh 30 per minute, burst 20 per session (keyed by the session's person); and the global per-address limiter skips them. The password-work gate counts nothing per address either (same owner rule): it is one process-wide pool (`MAX_CONCURRENT` 16, 4 kept for signed-in work, so 12 for sign-in) plus at most 1 running check per person (`MAX_PER_PERSON`). Forty people behind one address signing in at the same instant share the 12 slots and finish in about four rounds of 30 to 50 ms, inside the 2 s queue timeout (`TestHTTP_Login_FortyAtOnceFromOneAddress`); a shift start of several hundred within one second would queue past it and see `503 service_busy` + `Retry-After`: raise `MAX_CONCURRENT` (with the container memory and `GOMEMLIMIT`) or `QUEUE_TIMEOUT` for that, or add replicas. **The edge is the only volumetric bound on these requests, and a blocking launch gate:** see "Launch gate" (L1) at the top, with the BFF paths it must cover (never Go's `/api/v1/auth/*`, which no browser reaches); ADR 0068 D11 addendum 2 records the accepted password-spraying risk and its numbers.
