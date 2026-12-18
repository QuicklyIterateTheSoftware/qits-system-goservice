-- name: CreateWorkVolume :one
insert into work_volume (
    owner_app, work_key, target_id, volume_name, created_at, peak_release_memory, run_started_at
) values (
    $1, $2, $3, $4, $5, $6, $7
) returning *;

-- name: GetWorkVolume :one
select * from work_volume where owner_app = $1 and work_key = $2;

-- name: GetWorkVolumeForUpdate :one
select * from work_volume where owner_app = $1 and work_key = $2 for update;

-- name: ListWorkVolumesFiltered :many
select * from work_volume
where (sqlc.narg('owner_app')::text is null or owner_app = sqlc.narg('owner_app')::text)
  and (sqlc.narg('target_id')::uuid is null or target_id = sqlc.narg('target_id')::uuid)
order by owner_app, work_key;

-- name: ListAllWorkVolumes :many
select * from work_volume order by owner_app, work_key;

-- name: ListHeldWorkVolumesByTarget :many
select * from work_volume
where target_id = $1 and purge_requested_at is null and lost_at is null
order by work_key;

-- name: ListPurgingWorkVolumesByTarget :many
select * from work_volume
where target_id = $1 and purge_requested_at is not null
order by work_key;

-- name: ListReleaseWorkVolumesByTargetForUpdate :many
select * from work_volume
where target_id = $1 and lost_at is null and work_key like 'rel-%'
order by work_key
for update;

-- name: UpdateWorkVolumePurgeRequested :one
update work_volume
set purge_requested_at = $3
where owner_app = $1 and work_key = $2
returning *;

-- name: UpdateWorkVolumeLost :one
update work_volume
set lost_at = $3, lost_detail = $4
where owner_app = $1 and work_key = $2
returning *;

-- name: UpdateWorkVolumePeakMemory :exec
update work_volume
set peak_release_memory = greatest(peak_release_memory, $3)
where owner_app = $1 and work_key = $2;

-- name: DeleteWorkVolume :exec
delete from work_volume where owner_app = $1 and work_key = $2;

-- name: DeleteWorkVolumesByTarget :exec
delete from work_volume where target_id = $1;

-- name: UpsertLostWorkVolume :exec
insert into lost_work_volume (target_id, volume_name, owner_app, work_key, lost_at)
values ($1, $2, $3, $4, $5)
on conflict (target_id, volume_name) do nothing;

-- name: ListLostWorkVolumesByTarget :many
select * from lost_work_volume where target_id = $1;

-- name: ListLostWorkVolumesByOwnerAndWorkKey :many
select * from lost_work_volume where owner_app = $1 and work_key = $2;

-- name: DeleteLostWorkVolume :exec
delete from lost_work_volume where target_id = $1 and volume_name = $2;

-- name: UpsertReleaseRequestPeak :exec
insert into release_request_peak (owner_app, work_key, target_id, peak_release_memory, purged_at, run_started_at)
values ($1, $2, $3, $4, $5, $6)
on conflict (owner_app, work_key) do update set
    target_id = excluded.target_id,
    peak_release_memory = greatest(release_request_peak.peak_release_memory, excluded.peak_release_memory),
    purged_at = excluded.purged_at,
    run_started_at = case
        when release_request_peak.run_started_at is null then excluded.run_started_at
        when excluded.run_started_at is null then release_request_peak.run_started_at
        else least(release_request_peak.run_started_at, excluded.run_started_at)
    end;

-- name: GetReleaseRequestRunStartedAt :one
select run_started_at from release_request_peak
where owner_app = $1 and work_key = $2;

-- name: ListNewestReleaseRequestPeaks :many
-- The newest peaks above an idle hold (qits-4016, qits-4049): one at or under it learned nothing,
-- and is left out before the count is taken, as in the Java service.
select peak_release_memory from release_request_peak
where peak_release_memory > sqlc.arg('idle')::int
order by purged_at desc, owner_app, work_key
limit sqlc.arg('count');

-- name: DeleteOldReleaseRequestPeaks :exec
delete from release_request_peak where purged_at < $1;

-- name: ListMountedReleaseWorkVolumeKeys :many
-- The release work volumes a RELEASE lease was asked for since the volume was held (qits-4049):
-- a volume no lease mounted yet counts on its target only for the provision grace.
select distinct v.owner_app, v.work_key from work_volume v
join lease l on l.owner_app = v.owner_app and l.work_key = v.work_key
where l.slot_type = 'RELEASE' and l.requested_at >= v.created_at
  and v.purge_requested_at is null and v.lost_at is null;
