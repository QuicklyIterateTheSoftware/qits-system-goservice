-- name: CreateLeaseExec :one
insert into lease_exec (
    id, lease_id, work_key, argv, env_keys, secret_env,
    workdir, start_key, state, created_at
) values (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9, $10
) returning *;

-- name: GetLeaseExec :one
select * from lease_exec where id = $1;

-- name: GetLeaseExecForUpdate :one
select * from lease_exec where id = $1 for update;

-- name: GetLeaseExecByStartKey :one
select * from lease_exec where lease_id = $1 and start_key = $2;

-- name: ListLeaseExecs :many
select * from lease_exec
where lease_id = $1
order by created_at, id;

-- name: ListLeaseExecsByStartKey :many
select * from lease_exec
where lease_id = $1 and start_key = $2
order by created_at, id;

-- name: ListRunningLeaseExecs :many
select * from lease_exec
where lease_id = $1 and state = 'RUNNING'
order by id;

-- name: ListRunningLeaseExecsByWorkKeyForUpdate :many
select * from lease_exec
where work_key = $1 and state = 'RUNNING'
for update;

-- name: UpdateLeaseExec :one
update lease_exec set
    state = $2,
    exit_code = $3,
    oom_killed = $4,
    detail = $5,
    started_at = $6,
    ended_at = $7
where id = $1
returning *;

-- name: ClearLeaseExecStartKey :exec
update lease_exec set start_key = null where id = $1;

-- name: ListEndedLeaseExecIDsBatch :many
select e.id
from lease_exec e
where e.state <> 'RUNNING'
  and coalesce(e.ended_at, e.created_at) < $1
  and (
      select count(*)
      from lease_exec e2
      where e2.lease_id = e.lease_id
        and (e2.created_at > e.created_at or (e2.created_at = e.created_at and e2.id > e.id))
  ) >= $2::bigint
limit $3;

-- name: DeleteLeaseExecsByIDs :execrows
delete from lease_exec where id = any($1::uuid[]);

-- name: GetReleasePreparer :one
select * from release_preparer where id = 1;

-- name: UpsertReleasePreparer :one
insert into release_preparer (id, owner_app, spec, spec_hash, updated_at)
values (1, $1, $2, $3, $4)
on conflict (id) do update set
    owner_app = excluded.owner_app,
    spec = excluded.spec,
    spec_hash = excluded.spec_hash,
    updated_at = excluded.updated_at
returning *;

-- name: DeleteReleasePreparer :exec
delete from release_preparer where id = 1;
