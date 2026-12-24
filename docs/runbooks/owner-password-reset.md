# Owner password reset

LeadKart sends no email. A member asks their company admin; a **company owner** (or a super-admin member) can only
be reset by LeadKart staff with `platform.users.manage`.

## Symptoms

An owner contacts support and cannot sign in.

## Check

1. **Make sure it is them**, by a channel an impostor does not control: a call to the number already on record, or
   in person. Do not trust a number or email given in the request.
2. If it is the second factor they lost, this is the wrong page: staff reset it with
   `POST /api/v1/platform/persons/{personId}/mfa-resets`
   (a super user: [locked-out-super-user.md](locked-out-super-user.md)).
3. If they are suspended or locked for a reason you do not know, find out first.

## Fix

In the app: Operator, Persons, search for them, reset the password. Or `POST
/api/v1/platform/persons/{personId}/password-resets` (find the id with `GET /api/v1/platform/persons`). Not your
own; another staff member's only by a super user; not while impersonating.

The temporary password is shown **once** and works for 24 hours. Every session is ended and they must choose a new
password at the next sign-in. Hand it over by the same trusted channel, not in the ticket or a group chat. If it is
lost or expires, repeat.

## Verify

They sign in and set a new password. The reset is recorded in
`common.audit_log_entry`:

```sh
echo "SELECT occurred_at_utc, action, user_id, succeeded FROM common.audit_log_entry WHERE action ILIKE '%password%' ORDER BY 1 DESC LIMIT 5;" | db
```

## Tell

The owner: "Your password was reset at your request on <date>. If you did not ask, call us at once." If they did
not ask: [breach-cert-in.md](breach-cert-in.md).
