-- name: InsertHoliday :exec
INSERT INTO people.holidays (id, tenant_id, on_date, name, kind, active, deactivation_reason)
VALUES (@id, @tenant_id, @on_date, @name, @kind, @active, @deactivation_reason);

-- name: GetHolidayForUpdate :one
SELECT id, tenant_id, on_date, name, kind, active, deactivation_reason FROM people.holidays WHERE tenant_id = @tenant_id AND id = @id FOR UPDATE;

-- name: UpdateHoliday :exec
UPDATE people.holidays SET name = @name, active = @active, deactivation_reason = @deactivation_reason
WHERE tenant_id = @tenant_id AND id = @id;

-- name: ListHolidaysInRange :many
SELECT id, tenant_id, on_date, name, kind, active, deactivation_reason FROM people.holidays
WHERE tenant_id = @tenant_id AND on_date BETWEEN @from_date AND @to_date
ORDER BY on_date, id;
