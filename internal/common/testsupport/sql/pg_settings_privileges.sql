-- Test-support access to session settings (GUCs) and catalogue privilege probes.
-- sqlc models these as plain function calls; no table is involved.

-- name: SetConfig :exec
SELECT set_config(@name::text, @value::text, @is_local::boolean);

-- name: ReadSetting :one
SELECT coalesce(current_setting(@name::text, true), '')::text AS value;

-- name: HasSchemaPrivilege :one
SELECT has_schema_privilege(current_user, @schema::text, @privilege::text)::boolean AS granted;

-- name: HasTablePrivilege :one
SELECT has_table_privilege(current_user, @relation::text, @privilege::text)::boolean AS granted;
