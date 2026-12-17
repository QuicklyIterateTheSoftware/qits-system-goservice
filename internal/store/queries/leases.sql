-- name: CreateLease :one
insert into lease (
    id, slot_type, owner_app, owner_ref, project_id, work_key,
    pin_target_id, avoid_target_id, builds, target_id, priority, state,
    spec, spec_hash, adopt, detail,
    requested_at, causation_id,
    release_memory, role, repository, image_build
) values (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9, $10, $11, $12,
    $13, $14, $15, $16,
    $17, $18,
    $19, $20, $21, $22
) returning *;

-- name: GetLease :one
select * from lease where id = $1;

-- name: GetLeaseForUpdate :one
select * from lease where id = $1 for update;

-- name: ListLeasesFiltered :many
select * from lease
where (
    (sqlc.narg('state')::text is null and state <> 'ENDED')
    or (sqlc.narg('state')::text is not null and state = sqlc.narg('state')::text)
)
  and (sqlc.narg('slot_type')::text is null or slot_type = sqlc.narg('slot_type')::text)
  and (sqlc.narg('target_id')::uuid is null or target_id = sqlc.narg('target_id')::uuid)
  and (sqlc.narg('owner_app')::text is null or owner_app = sqlc.narg('owner_app')::text)
order by requested_at, id;

-- name: ListQueuedLeases :many
select * from lease
where state = 'QUEUED'
order by priority desc, requested_at, id;

-- name: ListGrowingLeases :many
select * from lease
where state = 'RUNNING' and release_memory_requested is not null
order by priority desc, release_memory_requested_at, id;

-- name: ListOccupyingLeases :many
select * from lease
where state in ('GRANTED', 'RUNNING', 'ENDING')
order by requested_at, id;

-- name: ListOccupyingLeasesByTarget :many
select * from lease
where target_id = $1 and state in ('GRANTED', 'RUNNING', 'ENDING')
order by requested_at, id;

-- name: ListEndingLeases :many
select * from lease
where state = 'ENDING'
order by ending_since, id;

-- name: ListGrantedWithoutWorkKey :many
select * from lease
where state = 'GRANTED' and work_key is null and target_id is not null
order by granted_at, id;

-- name: ListGrantedUnreported :many
select * from lease
where state = 'GRANTED' and detail is null and target_id is not null
order by granted_at, id;

-- name: ListOnTargetsForAbsentDeadline :many
select * from lease
where target_id is not null
  and (
      (state = 'RUNNING' and slot_type in ('CI', 'RELEASE', 'IMAGE_BUILD') and (role is null or role <> 'PREPARER'))
      or (state = 'GRANTED' and work_key is not null)
      or state = 'ENDING'
  )
order by requested_at, id;

-- name: ListTargetEstateLeases :many
select * from lease
where target_id = $1 and state in ('GRANTED', 'RUNNING', 'EXITED', 'FAILED', 'ENDING')
order by requested_at, id;

-- name: ListPreparerLeases :many
select * from lease
where role = 'PREPARER' and state <> 'ENDED'
order by requested_at, id;

-- name: ListLiveLeasesByOwnerAndWorkKey :many
select * from lease
where owner_app = $1 and work_key = $2 and state <> 'ENDED'
order by requested_at, id;

-- name: ListReleaseLeasesOnTargetNonPreparer :many
select * from lease
where target_id = $1
  and slot_type in ('RELEASE', 'IMAGE_BUILD')
  and state <> 'ENDED'
  and (role is null or role <> 'PREPARER')
order by requested_at, id;

-- name: ListLiveLeasesWithProjectOnTarget :many
select * from lease
where target_id = $1 and state in ('GRANTED', 'RUNNING', 'EXITED', 'FAILED', 'ENDING');

-- name: CountLiveLeasesOnTarget :one
select count(*)::bigint from lease
where target_id = $1 and state <> 'ENDED';

-- name: CountInUseWorkVolumeLeases :one
select count(*)::bigint from lease
where owner_app = $1 and work_key = $2
  and state in ('GRANTED', 'RUNNING', 'EXITED', 'FAILED', 'ENDING');

-- name: CountRunningCiOnTarget :one
select count(*)::bigint from lease
where target_id = $1 and slot_type = 'CI'
  and state in ('GRANTED', 'RUNNING', 'ENDING');

-- name: NewestImageBySlotType :one
select coalesce(spec->>'image', '')::text as image from lease
where slot_type = $1 and state <> 'ENDED'
order by requested_at desc, id desc
limit 1;

-- name: LastGrantedCharges :many
select distinct on (target_id, slot_type)
    target_id, slot_type, spec
from lease
where target_id is not null and granted_at is not null
order by target_id, slot_type, granted_at desc, id desc;

-- name: NewestGrantedChargeBySlotType :many
select distinct on (slot_type)
    slot_type, spec
from lease
where granted_at is not null
order by slot_type, granted_at desc, id desc;

-- name: UsedCountsByTargetAndSlotType :many
select target_id, slot_type, count(*)::int as cnt
from lease
where target_id is not null and state in ('GRANTED', 'RUNNING', 'ENDING')
group by target_id, slot_type;

-- name: RunningLeaseCountsExcludingPreparer :many
select target_id, count(*)::int as cnt
from lease
where target_id is not null
  and state in ('GRANTED', 'RUNNING', 'ENDING')
  and (role is null or role <> 'PREPARER')
group by target_id;

-- name: UpdateLease :one
update lease set
    target_id = $2,
    avoid_target_id = $3,
    priority = $4,
    state = $5,
    spec = $6,
    spec_hash = $7,
    exit_code = $8,
    detail = $9,
    granted_at = $10,
    started_at = $11,
    ended_at = $12,
    ending_since = $13,
    ending_nudged_at = $14,
    oom_kills = $15,
    oom_events = $16,
    memory_peak_bytes = $17,
    oom_killed = $18,
    resolvers = $19,
    resolvers_stale = $20,
    generation = $21,
    release_memory = $22,
    release_memory_requested = $23,
    release_memory_requested_at = $24,
    memory_limit_bytes = $25,
    digest = $26
where id = $1
returning *;

-- name: MarkLeaseEndingNudged :execrows
update lease
set ending_nudged_at = $3
where id = $1
  and state = 'ENDING'
  and (
      ($2::timestamptz is null and ending_nudged_at is null)
      or ($2::timestamptz is not null and ending_nudged_at = $2)
  );

-- name: UpdateRequestLeasesPriority :exec
update lease
set priority = $3
where owner_app = $1 and work_key = $2 and state <> 'ENDED';

-- name: DeleteEndedLeasesBatch :execrows
with priced as (
    select distinct on (l0.target_id, l0.slot_type) l0.id
    from lease l0
    where l0.target_id is not null and l0.granted_at is not null
    order by l0.target_id, l0.slot_type, l0.granted_at desc, l0.id desc
),
victims as (
    select l.id
    from lease l
    where l.state = 'ENDED'
      and coalesce(l.ended_at, l.requested_at) < $1
      and l.id not in (select id from priced)
    limit $2
)
delete from lease where id in (select id from victims);
