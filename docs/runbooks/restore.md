# Restore

**There is no backup.** The repository has no backup job, no restore script, no point-in-time recovery and no
managed database: the data is the `postgres_data` Docker volume on one host. Whether production uses a managed
database or a self-run one is not yet decided. The target (lose at most 1 minute, be back in 2 hours) **cannot be
met** until that is built. Set up backups before the first real customer.

## Symptoms

`dc ps` shows postgres unhealthy or restarting, `/health` fails, the host is gone, or rows are missing or wrong.

## Check

`dc logs --since 30m postgres`. If postgres only stopped (disk full, restart), fix that and `dc up -d postgres`;
do not restore.

## Fix

What can be done today is a dump taken by hand. Take one before any risky change, and keep it off the host:

```sh
docker exec leadkart-postgres sh -c 'pg_dump -U "$POSTGRES_USER" -Fc "$POSTGRES_DB"' > leadkart-$(date +%F-%H%M).dump
```

The dump is every company's data: encrypt it and limit who holds it. It does not include roles. Also keep a copy
of `/etc/leadkart/.env` in a secrets store: without its keys a restored database is partly unreadable (second
factors need `LEADKART_IDENTITY__MFA_KEYS`). Uploaded files and documents are in the S3 bucket, not on the host.

Restoring a dump onto an **empty** volume (standard Postgres; **never rehearsed here**, so try it on a spare
machine before you need it):

```sh
dc up -d postgres        # first boot of an empty volume runs docker/postgres/init.sql
docker exec -i leadkart-postgres sh -c 'pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --exit-on-error' < <file>.dump
# init.sql gives leadkart_app a placeholder password: set the real one (POSTGRES_APP_PASSWORD)
echo "ALTER ROLE leadkart_app WITH PASSWORD '<POSTGRES_APP_PASSWORD>';" | db
dc up -d
```

If only some rows are wrong, restore the dump into a separate database and read from it; do not overwrite the live
one. Everything written after the dump is lost.

## Verify

`curl -s http://127.0.0.1:9090/health` is healthy, the api started without a privilege error
([grants-repair.md](grants-repair.md)), you can sign in, and the newest records are as recent as you expect.

## Tell

The owner and every affected company: "LeadKart was restored from a copy taken at <time, IST>. Anything entered
after that time is missing; please check and enter it again." If data was lost or exposed by an attack, also follow
[breach-cert-in.md](breach-cert-in.md).
