# Sign-in flood

Password hashing has a fixed pool, so a flood of sign-ins shows as refusals and a queue (ADR 0068).

## Symptoms

- `Argon2Busy`, `Argon2BusyAuthenticated`, `Argon2Queue`, `Argon2Saturated`, `PhantomRowsGrowing`, `PhantomRowsClimbing`.
- `EdgeSigninBlocked`: the edge answered 429 to a sign-in.
- `AccountLimitCapped`, `TrustedProxyHeaderUnusable`.

## Check

The caddy logs for the client addresses of `POST /signin`, and the edge's own block counts. For `TrustedProxyHeaderUnusable`, check that `LEADKART_HTTP__TRUSTED_PROXIES` still matches the web container's address.

## Fix

Tighten the edge rules in `docker/caddy/Caddyfile` or block the source. `Argon2BusyAuthenticated` without a flood means the pool is too small: raise `LEADKART_ARGON2__MAX_CONCURRENT` with `GOMEMLIMIT` and the container memory in mind, and change the `Argon2Saturated` threshold with it. `PhantomRows*`: check that the `identity.login_phantom_purge` job runs (`worker-down.md`).

## Verify

The queue returns to 0 and no new refusals for 10 minutes.

## Tell

Tell an affected company when it can sign in again.
