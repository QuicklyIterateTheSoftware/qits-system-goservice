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
