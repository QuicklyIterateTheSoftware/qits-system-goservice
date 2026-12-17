-- qits-3705: a target's maintenance windows.

-- name: SetTargetMaintenance :one
update target set
    maintenance_starts_at = $2,
    maintenance_until = $3,
    maintenance_reason = $4,
    maintenance_leases = $5,
    maintenance_set_by = $6,
    maintenance_set_at = $7,
    maintenance_leases_ended_at = null
where id = $1
returning *;

-- name: ClearTargetMaintenance :exec
update target set
    maintenance_starts_at = null,
    maintenance_until = null,
    maintenance_reason = null,
    maintenance_leases = null,
    maintenance_set_by = null,
    maintenance_set_at = null,
    maintenance_leases_ended_at = null
where id = $1;

-- name: UpdateTargetMaintenanceLeasesEndedAt :exec
update target set maintenance_leases_ended_at = $2 where id = $1;

-- name: UpdateTargetMaintenanceAnnouncedAt :exec
update target set maintenance_announced_at = $2 where id = $1;

-- name: ListTargetIDs :many
select id from target order by name;

-- name: ListMaintenanceSchedules :many
select * from target_maintenance_schedule order by created_at, id;

-- name: ListMaintenanceSchedulesByTarget :many
select * from target_maintenance_schedule where target_id = $1 order by created_at, id;

-- name: CountMaintenanceSchedulesByTarget :one
select count(*) from target_maintenance_schedule where target_id = $1;

-- name: CreateMaintenanceSchedule :one
insert into target_maintenance_schedule (
    id, target_id, days, start_time, end_time, zone, reason, created_by, created_at
) values (
    $1, $2, $3, $4, $5, $6, $7, $8, $9
) returning *;

-- name: GetMaintenanceSchedule :one
select * from target_maintenance_schedule where id = $1;

-- name: DeleteMaintenanceSchedule :exec
delete from target_maintenance_schedule where id = $1;

-- name: ListLeasesToEndForMaintenance :many
select id from lease
where target_id = $1 and state in ('GRANTED', 'RUNNING') and role is null
order by id;
