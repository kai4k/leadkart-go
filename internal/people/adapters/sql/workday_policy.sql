-- name: GetWorkdayPolicy :one
SELECT tenant_id, version, work_start_minute, late_grace_minutes, half_day_min_minutes,
    full_day_min_minutes, weekly_off_weekdays, saturday_off_weeks, updated_at, leave_year_start_month,
    report_mode, report_due_minute FROM people.workday_policies WHERE tenant_id = @tenant_id;

-- name: GetWorkdayPolicyForUpdate :one
SELECT tenant_id, version, work_start_minute, late_grace_minutes, half_day_min_minutes,
    full_day_min_minutes, weekly_off_weekdays, saturday_off_weeks, updated_at, leave_year_start_month,
    report_mode, report_due_minute FROM people.workday_policies WHERE tenant_id = @tenant_id FOR UPDATE;

-- name: InsertWorkdayPolicyIfAbsent :exec
INSERT INTO people.workday_policies (tenant_id, version, work_start_minute, late_grace_minutes,
    half_day_min_minutes, full_day_min_minutes, weekly_off_weekdays, saturday_off_weeks, leave_year_start_month, report_mode, report_due_minute, updated_at)
VALUES (@tenant_id, 0, @work_start_minute, @late_grace_minutes, @half_day_min_minutes,
    @full_day_min_minutes, @weekly_off_weekdays, @saturday_off_weeks, @leave_year_start_month, @report_mode, @report_due_minute, @updated_at)
ON CONFLICT (tenant_id) DO NOTHING;

-- name: UpdateWorkdayPolicy :exec
UPDATE people.workday_policies SET version = @version, work_start_minute = @work_start_minute,
    late_grace_minutes = @late_grace_minutes, half_day_min_minutes = @half_day_min_minutes,
    full_day_min_minutes = @full_day_min_minutes, weekly_off_weekdays = @weekly_off_weekdays,
    saturday_off_weeks = @saturday_off_weeks, leave_year_start_month = @leave_year_start_month,
    report_mode = @report_mode, report_due_minute = @report_due_minute, updated_at = @updated_at
WHERE tenant_id = @tenant_id;
