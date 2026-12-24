# Sign-in flood

## Symptoms

People get "too many requests" (429) or "busy" (503 `service_busy`) at sign-in. 429 is a rate limit; 503 means
all password-check slots stayed full.

## Check

```sh
dc logs --since 15m caddy | grep -c '"status":429'          # refused at the edge
dc logs --since 15m api | grep -E 'service_busy|"status":(429|503)' | tail -20
docker stats --no-stream leadkart-api leadkart-caddy
dc logs --since 15m caddy | grep '/signin' | grep -o '"remote_ip":"[^"]*"' | sort | uniq -c | sort -rn | head
```

Without an OpenTelemetry collector (none is deployed) the `leadkart.identity.argon2.*` counters go nowhere; logs
are what you have. One address or many? A shift start at one office also looks like a burst from one address.

## Fix

- **A few addresses:** block them in the host's or provider's firewall (no host yet, so no command).
  `docker/caddy/Caddyfile` has no block list.
- **Edge limits:** lower `events` in the `signin` / `signin_net` zones of `caddy/Caddyfile`, then
  `dc up -d --force-recreate caddy`. A whole office behind one address shares `signin`.
- **Turn the captcha on:** in `/etc/leadkart/.env` set `LEADKART_IDENTITY__SIGN_IN_CAPTCHA=required` and
  `LEADKART_IDENTITY__CAPTCHA_KEY` (`openssl rand -base64 32`), then `dc up -d api`.
- **503 and the host has spare memory:** raise `LEADKART_ARGON2__MAX_CONCURRENT` (default 16) together with
  `GOMEMLIMIT` (default 900MiB), then `dc up -d api`. Each slot costs memory
  ([checklist](../deploy/production-checklist.md), "Configuration reference"): raising slots alone can get the api
  killed. During a flood from outside, do not raise it: that lets more guesses through.

Account lockout protects single accounts by itself; do not clear it during a flood.

## Verify

The 429 and 503 counts fall, and you can sign in from a normal connection. Put the edge limits back afterwards.

## Tell

Only if real users were refused: "Sign-in was unreliable between <time> and <time> (IST). Your data was not
affected." If any account was actually entered, follow [breach-cert-in.md](breach-cert-in.md).
