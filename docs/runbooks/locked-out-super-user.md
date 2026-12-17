# A super user who lost their second factor

A LeadKart staff member who lost the phone is reset by a colleague (`POST /platform/persons/{id}/mfa-resets`; a
staff member's factor by a super user only, never one's own). A **sole** super user has no such colleague. With a
recovery code they need nobody: the code signs them in. Without one, an operator with access to the server runs
`cmd/mfa-reset` (ADR 0088).

## Prevent it

- **Two super users**, two people, each with their own phone: either resets the other in the app, and this page is
  never needed. A super user gives a second staff member the SuperAdmin role in the staff company.
- Each keeps their ten recovery codes away from the phone.

## Before you run it

1. **Make sure it is them**, by a channel an attacker with their password does not have (in person, a known phone
   number). This command is what someone who stole the password would ask for.
2. **Have the person at the sign-in page, password in hand.** After the reset the next one to sign in with the
   password sets up the new authenticator. If the password may be known to someone else, close the public edge to
   everyone but the person's address until step 2 of "After" is done.

## Run it

It needs the api's database address (`LEADKART_POSTGRES__DSN`) and nothing else: no key, no password of a person.

From a checkout, where the database is reachable:

```sh
LEADKART_POSTGRES__DSN=… go run ./cmd/mfa-reset --email <sign-in email> --reason "<why, 10 to 500 characters>"
```

On the production host the database is reachable only inside the compose network and the images do not carry the
command. Build it from the deployed release tag for the host's processor, copy it there, and run it as a one-off
container of the `api` service, which already holds the address (use the same `-f` and `--env-file` as the deploy):

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o <a folder outside the repo>/mfa-reset ./cmd/mfa-reset
# on the host
chmod 755 ./mfa-reset
docker compose -f compose.prod.yml run --rm --no-deps -v "$PWD/mfa-reset:/mfa-reset:ro" --entrypoint /mfa-reset api \
  --email <sign-in email> --reason "<why, 10 to 500 characters>"
rm ./mfa-reset
```

It prints the person's id, the factor's id and how many logins it signed out. In one transaction it did what the
staff reset does: the factor, its recovery codes and any pending replacement revoked, the count of wrong codes and
its lock ended, every login's stamp rotated, every session ended, the person told in their inbox.

| It says | Meaning |
|---|---|
| `the person holds no second factor` | Nothing to reset: the person signs in with the password and sets one up. |
| `person: not found` | No one signs in with that email; check it (`LEADKART_SUPERADMIN__EMAIL` may be out of date). |
| `a reason of 10 to 500 characters is required` | Nothing was done. |

**It does not reset a password.** A password somebody else may know is changed in "After"; a forgotten one is another
super user's reset (ADR 0078), which is one more reason to have two.

## After

1. The person signs in and sets up the new authenticator **at once**, and stores the new recovery codes. An access token
   from before lives at most 30 seconds.
2. The person changes the password if anyone else may know it, or if a notice says wrong codes were entered.
3. Check the trail: one row, no actor, your reason.

```sql
SELECT occurred_at_utc, payload FROM common.audit_log_entry
WHERE  action = 'mfa_reset.factor_reset' ORDER BY occurred_at_utc DESC LIMIT 5;
```

4. Give a second person the SuperAdmin role, if that is why you are here.
