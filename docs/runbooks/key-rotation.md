# Key rotation

## Symptoms

A secret leaked or may have, someone with server access left, or it is a planned change.

## Check

Find which secret, and who could use it. All live in `/etc/leadkart/.env` (keep the old file until you have
verified). New random values: `openssl rand -base64 32` (48 for the JWT and cookie secrets). After editing, always
`dc up -d` the services named below: a restart does not re-read the file.

## Fix

| Secret | Steps | What people notice |
|---|---|---|
| `JWT_SIGNING_KEY` + `JWT_KEY_ID` | new value and a new id; `dc up -d api worker` | **Off-peak.** Every access token is refused at once and some people are signed out. `compose.prod.yml` passes no previous keys, so there is no overlap window. |
| `LEADKART_IDENTITY__LOCKOUT_KEY` | replace; `dc up -d api` | counts of wrong sign-ins for unknown emails restart |
| `LEADKART_PAGINATION__CURSOR_KEYS` | put `<newid>:<key>` **in front**, keep the old one after a comma; `dc up -d api`; drop the old one a day later | nothing (dropping it early: a list restarts with `invalid_cursor`) |
| `LEADKART_IDENTITY__CAPTCHA_KEY` | replace; `dc up -d api` | a challenge already on screen fails once |
| `SCOPE_COOKIE_SECRET` | replace; `dc up -d web` | the web forgets the chosen scope |
| `LEADKART_IDENTITY__MFA_KEYS` | see below | nothing if done in order |
| `POSTGRES_APP_PASSWORD` | `echo "ALTER ROLE leadkart_app WITH PASSWORD '<new>';" \| db`, edit the file, `dc up -d api worker` | a few seconds of errors |
| `POSTGRES_OWNER_PASSWORD` | `ALTER ROLE <POSTGRES_OWNER> ...` the same way, then edit the file (it is read only when the volume is first created) | nothing |
| `REDIS_PASSWORD` | edit; `dc up -d redis api worker` | a short outage |
| `LEADKART_OBJECT_STORE__ACCESS_KEY_ID` / `__SECRET_ACCESS_KEY` | create the new key at the storage provider, edit, `dc up -d api worker`, then delete the old key there | nothing |

The password goes inside a database URL: use letters and digits, or percent-encode it.

### MFA keys

1. Put `<newid>:<key>` in front, **keep the old entry**; `dc up -d api`.
2. Move factors to the new key with `cmd/mfa-keys`. **No released image contains it**, so it needs a source checkout
   with Go on the host (postgres listens on `127.0.0.1:5432`) and two variables set, `LEADKART_POSTGRES__DSN` and
   `LEADKART_IDENTITY__MFA_KEYS`:

   ```sh
   go run ./cmd/mfa-keys status
   go run ./cmd/mfa-keys reseal --reason "<why, 10 to 500 characters>"
   go run ./cmd/mfa-keys status
   ```
3. Remove the old entry **only** when `status` shows `factors=0 recovery_codes=0` for it. Recovery codes are not
   moved: those people must replace them first. If the old key leaked, tell them to do it now.

WAL backup keys: there are no backups yet ([restore.md](restore.md)).

## Verify

`dc ps` all healthy, `curl -s http://127.0.0.1:9090/health`, then sign in (with a second factor), open a list and
upload a file. Then revoke or destroy the old secret where it was issued.

## Tell

Only if people were signed out: "For security we asked you to sign in again." A leaked secret may be a breach:
[breach-cert-in.md](breach-cert-in.md).
