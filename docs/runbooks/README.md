# Runbooks

For the one or two people running LeadKart during an incident. There is **no alerting stack and no production
host yet**: nothing pages you, so you notice by a report or by looking, and every step that names a host path
assumes the layout of `docker/compose.prod.yml` and the [production checklist](../deploy/production-checklist.md).
Nothing here has been rehearsed on a production host.

| Trouble | Runbook |
|---|---|
| The database or the whole host is lost | [restore.md](restore.md) |
| Things saved but nothing follows: orders, stock, notifications, exports stay pending | [worker-down.md](worker-down.md) |
| One action never happened (a dead letter) | [dead-letters.md](dead-letters.md) |
| Sign-in is slow or refused for many people | [sign-in-flood.md](sign-in-flood.md) |
| A secret must be replaced | [key-rotation.md](key-rotation.md) |
| The api or worker will not start: missing privilege | [grants-repair.md](grants-repair.md) |
| Someone got in, or data got out | [breach-cert-in.md](breach-cert-in.md) (**6 hours** to report) |
| A company owner cannot sign in | [owner-password-reset.md](owner-password-reset.md) |
| A super user lost their second factor | [locked-out-super-user.md](locked-out-super-user.md) |

## Shell setup (the other runbooks use `dc` and `db`)

On the host, in the folder that holds `compose.prod.yml`:

```sh
dc()  { docker compose --env-file /etc/leadkart/.env -f compose.prod.yml "$@"; }
db()  { docker exec -i leadkart-postgres sh -c 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"'; }

dc ps                                   # every service and its health
dc logs --since 30m api                 # also: worker, web, caddy, postgres, redis
curl -s http://127.0.0.1:9090/health    # the api's own check of postgres and redis
echo 'SELECT now();' | db               # SQL goes in on stdin, as the owner role
```

`dc up -d <service>` recreates a container whose settings changed, and **a recreated container loses its logs**:
save them first if they matter (`dc logs --no-color api > api.log`).
