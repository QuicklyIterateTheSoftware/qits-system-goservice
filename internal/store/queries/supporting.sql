-- name: InsertTargetAudit :exec
insert into target_audit (
    id, at, actor, roles, target_id, lease_id, operation, resource, args, outcome, detail
) values (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
);

-- name: ListTargetAudit :many
select * from target_audit
where target_id = $1
order by at desc, id
limit $2;

-- name: GetWarmImage :one
select * from warm_image where slot_type = $1;

-- name: ListWarmImages :many
select * from warm_image;

-- name: UpsertWarmImage :one
insert into warm_image (slot_type, package_name, version, image, updated_at, causation_id)
values ($1, $2, $3, $4, $5, $6)
on conflict (slot_type) do update set
    package_name = excluded.package_name,
    version = excluded.version,
    image = excluded.image,
    updated_at = excluded.updated_at,
    causation_id = excluded.causation_id
returning *;

-- name: GetWarmImagePendingRelease :one
select * from warm_image_pending_release where slot_type = $1;

-- name: UpsertWarmImagePendingRelease :exec
insert into warm_image_pending_release (slot_type, package_name, version, queued_at, causation_id)
values ($1, $2, $3, $4, $5)
on conflict (slot_type) do update set
    package_name = excluded.package_name,
    version = excluded.version,
    queued_at = excluded.queued_at,
    causation_id = excluded.causation_id;

-- name: ListWarmImagePendingReleases :many
select * from warm_image_pending_release order by slot_type;

-- name: DeleteWarmImagePendingRelease :exec
delete from warm_image_pending_release where slot_type = $1 and version = $2;

-- name: InsertLoginIssue :one
insert into login_issue (
    id, subject, harness, target_id, target_name, issue, opened_at
) values (
    $1, $2, $3, $4, $5, $6, $7
) returning *;

-- name: ListOpenLoginIssues :many
select * from login_issue
where resolved_at is null
order by opened_at, id;

-- name: ResolveLoginIssue :exec
update login_issue
set resolved_at = $2, resolution = $3
where id = $1 and resolved_at is null;

-- name: ListLoginIssueSightings :many
select * from login_issue_sighting;

-- name: UpsertLoginIssueSighting :exec
insert into login_issue_sighting (subject, harness, first_reading_at, first_pass_at)
values ($1, $2, $3, $4)
on conflict (subject, harness) do nothing;

-- name: DeleteLoginIssueSighting :exec
delete from login_issue_sighting where subject = $1 and harness = $2;

-- name: DeleteAllLoginIssueSightings :exec
delete from login_issue_sighting;
