-- name: CreateLease :one
insert into lease (
    id, slot_type, owner_app, owner_ref, project_id, work_key,
    pin_target_id, avoid_target_id, target_id, priority, state,
    spec, spec_hash, adopt, detail,
    requested_at, causation_id,
    release_memory, role, repository, image_build, reserved
) values (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9, $10, $11,
    $12, $13, $14, $15,
    $16, $17,
    $18, $19, $20, $21, $22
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

-- The next two are what the live stream reads after a change (qits-5566). The first comes with every
-- commit while somebody listens, so it goes by indexes only, past the thousands of ENDED leases.
-- name: ListLeasesLiveOrWithID :many
select * from lease
where state in ('QUEUED', 'GRANTED', 'RUNNING', 'EXITED', 'FAILED', 'ENDING')
   or id = any(sqlc.arg('ids')::uuid[]);

-- name: ListLeasesEndedSince :many
select * from lease
where state = 'ENDED' and ended_at >= sqlc.arg('since')::timestamptz;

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

-- name: ListOccupyingLeasesByTargetForUpdate :many
-- For a caller that writes them back with UpdateLease (qits-5159).
select * from lease
where target_id = $1 and state in ('GRANTED', 'RUNNING', 'ENDING')
order by requested_at, id
for update;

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
      (state = 'RUNNING' and slot_type in ('RELEASE', 'IMAGE_BUILD') and (role is null or role <> 'PREPARER'))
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

-- name: NewestImageBySlotType :one
select coalesce(spec->>'image', '')::text as image from lease
where slot_type = $1 and state <> 'ENDED'
order by requested_at desc, id desc
limit 1;

-- The slot type here is the one a lease counts as (SlotTypeCounted): a reserved WORKSPACE lease
-- counts on the desk pool (qits-4851). The same in the next two queries.
-- This one and the next choose the ids first and read spec for the chosen only: sorted with their
-- spec, the granted leases outgrow the sort memory and go to temporary files (qits-5595).
-- name: LastGrantedCharges :many
select l.target_id, n.slot_type, l.spec
from (
    select distinct on (target_id, (case when reserved then 'desk' else slot_type end)::text)
        id, (case when reserved then 'desk' else slot_type end)::text as slot_type
    from lease
    where target_id is not null and granted_at is not null
    order by target_id, (case when reserved then 'desk' else slot_type end)::text, granted_at desc, id desc
) n
join lease l on l.id = n.id
order by l.target_id, n.slot_type;

-- name: NewestGrantedChargeBySlotType :many
select n.slot_type, l.spec
from (
    select distinct on ((case when reserved then 'desk' else slot_type end)::text)
        id, (case when reserved then 'desk' else slot_type end)::text as slot_type
    from lease
    where granted_at is not null
    order by (case when reserved then 'desk' else slot_type end)::text, granted_at desc, id desc
) n
join lease l on l.id = n.id
order by n.slot_type;

-- GrantedCharges answers the two above in one scan of the table (qits-5595): the newest granted lease
-- of each target and pool, and those whose target is gone, with a null target_id. The newest of a
-- pool is the one with the latest granted_at, then id, among its rows.
-- name: GrantedCharges :many
select l.target_id, n.slot_type, l.spec, l.granted_at, l.id
from (
    select distinct on (target_id, (case when reserved then 'desk' else slot_type end)::text)
        id, (case when reserved then 'desk' else slot_type end)::text as slot_type
    from lease
    where granted_at is not null
    order by target_id, (case when reserved then 'desk' else slot_type end)::text, granted_at desc, id desc
) n
join lease l on l.id = n.id
order by l.granted_at desc, l.id desc;

-- name: UsedCountsByTargetAndSlotType :many
select target_id, (case when reserved then 'desk' else slot_type end)::text as slot_type, count(*)::int as cnt
from lease
where target_id is not null and state in ('GRANTED', 'RUNNING', 'ENDING')
group by target_id, (case when reserved then 'desk' else slot_type end)::text;

-- name: RunningLeaseCountsExcludingPreparer :many
select target_id, count(*)::int as cnt
from lease
where target_id is not null
  and state in ('GRANTED', 'RUNNING', 'ENDING')
  and (role is null or role <> 'PREPARER')
group by target_id;

-- UpdateLease writes the whole row back, so the caller must hold the row lock of the lease since it
-- read it: without the lock it undoes an end or a new spec that came in between (qits-5159). It
-- leaves the priority alone, which has its own queries (qits-4740).
-- name: UpdateLease :one
update lease set
    target_id = $2,
    avoid_target_id = $3,
    state = $4,
    spec = $5,
    spec_hash = $6,
    exit_code = $7,
    detail = $8,
    granted_at = $9,
    started_at = $10,
    ended_at = $11,
    ending_since = $12,
    ending_nudged_at = $13,
    oom_kills = $14,
    oom_events = $15,
    memory_peak_bytes = $16,
    oom_killed = $17,
    resolvers = $18,
    resolvers_stale = $19,
    generation = $20,
    release_memory = $21,
    release_memory_requested = $22,
    release_memory_requested_at = $23,
    memory_limit_bytes = $24,
    digest = $25,
    memory_generation = greatest(memory_generation, $26),
    memory_limit_generation = $27
where id = $1
returning *;

-- The next three are the writes of an allocation pass. It holds no row lock, so each one writes only
-- if the lease is still what the pass decided for, and answers no row otherwise (qits-5159).
-- name: GrantQueuedLease :one
update lease set
    state = 'GRANTED',
    target_id = sqlc.arg('target_id')::uuid,
    granted_at = sqlc.arg('granted_at')::timestamptz,
    detail = null
where id = sqlc.arg('id')
  and state = sqlc.arg('read_state')
  and spec_hash is not distinct from sqlc.narg('read_spec_hash')
  and release_memory is not distinct from sqlc.narg('read_release_memory')
  and release_memory_requested is not distinct from sqlc.narg('read_release_memory_requested')
returning *;

-- name: GrowLease :one
-- generation_step is added to the stored generation, so that it never moves backwards.
update lease set
    release_memory = sqlc.arg('release_memory')::int,
    memory_generation = memory_generation + sqlc.arg('generation_step')::bigint,
    release_memory_requested = null,
    release_memory_requested_at = null,
    detail = null
where id = sqlc.arg('id')
  and state = sqlc.arg('read_state')
  and spec_hash is not distinct from sqlc.narg('read_spec_hash')
  and release_memory is not distinct from sqlc.narg('read_release_memory')
  and release_memory_requested is not distinct from sqlc.narg('read_release_memory_requested')
returning *;

-- name: SetLeaseDetail :one
update lease set detail = sqlc.narg('detail')
where id = sqlc.arg('id')
  and state = sqlc.arg('read_state')
  and spec_hash is not distinct from sqlc.narg('read_spec_hash')
  and release_memory is not distinct from sqlc.narg('read_release_memory')
  and release_memory_requested is not distinct from sqlc.narg('read_release_memory_requested')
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

-- name: SetLeasePriority :exec
update lease set priority = $2 where id = $1;

-- name: UpdateRequestLeasesPriority :exec
update lease
set priority = $3
where owner_app = $1 and work_key = $2 and state <> 'ENDED';

-- name: DeleteEndedLeasesBatch :execrows
-- A WORKSPACE lease goes at its own cutoff: an agent's lease is renewed many times a day.
-- Kept whatever their age are the leases the next grants are priced by (LastGrantedCharges,
-- NewestGrantedChargeBySlotType): the newest granted one of each target and pool, and for
-- workspaces also the newest whose target is gone, which prices a target that ran none yet.
with priced as (
    select distinct on (l0.target_id, l0.slot_type, l0.reserved) l0.id
    from lease l0
    where l0.granted_at is not null and (l0.target_id is not null or l0.slot_type = 'WORKSPACE')
    order by l0.target_id, l0.slot_type, l0.reserved, l0.granted_at desc, l0.id desc
),
victims as (
    select l.id
    from lease l
    where l.state = 'ENDED'
      and coalesce(l.ended_at, l.requested_at)
          < case when l.slot_type = 'WORKSPACE' then sqlc.arg('agent_cutoff')::timestamptz else sqlc.arg('cutoff')::timestamptz end
      and l.id not in (select id from priced)
    limit sqlc.arg('batch')
)
delete from lease where id in (select id from victims);
