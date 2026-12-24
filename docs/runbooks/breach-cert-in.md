# Breach: report to CERT-In within 6 hours

The 6 hours start when **you notice**, not when you understand it. Report with what you know and send more later.

## Symptoms

A sign-in nobody made, an unexplained super user or company, data seen outside, a leaked secret, changes on the
server, ransom or extortion messages, several refresh-token reuses ([dead-letters.md](dead-letters.md)).

## Check

Write down the time you noticed. **Save evidence before restarting or recreating anything** (recreating a container
deletes its logs; web and caddy keep only 5 files of 50 MB):

```sh
E=incident-$(date +%F); mkdir $E
for s in api worker web caddy postgres redis; do dc logs --no-color --timestamps $s > $E/$s.log; done
docker exec leadkart-postgres sh -c 'pg_dump -U "$POSTGRES_USER" -Fc "$POSTGRES_DB"' > $E/db.dump
db > $E/audit.txt <<'SQL'
SELECT occurred_at_utc, action, succeeded, user_id, tenant_id, correlation_id, failure_reason
FROM common.audit_log_entry WHERE occurred_at_utc > now() - interval '7 days' ORDER BY occurred_at_utc;
SQL
sha256sum $E/* > SHA256SUMS
```

Keep copies off the host.
CERT-In requires logs be kept 180 days; **nothing in the repository does that yet**.

## Fix (contain)

- Stop one account: `POST /api/v1/platform/persons/{personId}/global-suspend` with `{"reason": "..."}`
  (app: Operator, Persons). Undo: `.../lift-global-suspension`.
- Stop one company: `POST /api/v1/tenants/{tenantId}/suspend`; undo `/activate`. Tokens already issued can live up
  to 600 s.
- Stop everything: `dc stop caddy` (closes the public site, keeps data and logs).
- A secret is out: [key-rotation.md](key-rotation.md). There is no command that ends every session at once.
- Who did what: `GET /api/v1/tenants/{tenantId}/audit/events`; staff reading or changing a company's records:
  `GET /api/v1/platform/audit/access`.

## Tell

1. **CERT-In, within 6 hours:** `incident@cert-in.org.in` (forms at <https://www.cert-in.org.in>). Give: who is
   reporting and how to reach them, time noticed (IST), type of incident, systems and addresses affected, what you
   see, what you have done. No point of contact has been named yet: name one now, and before any incident.
2. **The affected companies,** without delay: "On <date, time IST> we noticed <what happened>. Data affected:
   <what>. We have <done>. Please <change passwords / check records>. Contact: <name, phone>."
3. **Data Protection Board,** if personal data is involved: without delay, with a detailed report within 72 hours.
   Affected persons must be told too. Confirm the current DPDP rules with a lawyer.

## Verify

The way in is closed, the old secrets no longer work, no new suspicious entries in the audit log for a day, the
reports are sent and their acknowledgements filed with the evidence.
