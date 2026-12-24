# Grants repair

## Symptoms

After a deploy or a restore the api or worker restarts in a loop, its log saying `leadkart_app` lacks a privilege
(or `USAGE on schema`), or holds one it must not. Usual cause: migrations ran before the role existed, and
`migrate up` does **not** apply them again.

## Check

```sh
dc logs --since 10m api worker | grep -iE 'privilege|USAGE|holds' | tail
echo '\du leadkart_app' | db
```

## Fix

Run the repair in the production checklist, section
["The application role"](../deploy/production-checklist.md#the-application-role): create the role if it is
missing, re-run the Up sections of the listed migrations, then `migrate up`. The list is kept there only, because a
test holds it to the code.

On the host, two things differ: the migrate image has no shell or `psql`, so the loop needs a checkout of the
**deployed release's** `migrations/` folder; and feed each file to `db` in place of
`psql -v ON_ERROR_STOP=1 "$OWNER_DATABASE_URL"`. Then `dc run --rm migrate up` and `dc up -d api worker`.

## Verify

Both containers stay healthy in `dc ps`, with no privilege error in their logs.

## Tell

Nobody, unless the outage was visible: "LeadKart was unavailable between <time> and <time> (IST)."
