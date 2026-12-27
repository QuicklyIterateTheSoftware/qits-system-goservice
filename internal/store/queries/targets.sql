-- name: CreateTarget :one
insert into target (
    id, name, description, slots_total,
    reserved_workspace, reserved_desk,
    max_workspace, max_desk,
    slots_reported, slots_setting, slots_by_memory,
    registration_token_id, registration_token_subject,
    quarantined_at, quarantine_reason,
    created_at, causation_id
) values (
    $1, $2, $3, $4,
    $5, $6,
    $7, $8,
    $9, $10, $11,
    $12, $13,
    $14, $15,
    $16, $17
) returning *;

-- name: GetTarget :one
select * from target where id = $1;

-- name: GetTargetForUpdate :one
select * from target where id = $1 for update;

-- name: GetTargetByName :one
select * from target where name = $1;

-- name: GetTargetByClientID :one
select * from target where client_id = $1;

-- name: ListTargets :many
select * from target order by name;

-- name: UpdateTarget :one
update target set
    description = $2,
    slots_total = $3,
    reserved_workspace = $4,
    reserved_desk = $5,
    max_workspace = $6,
    max_desk = $7,
    slots_reported = $8,
    slots_setting = $9,
    slots_by_memory = $10,
    node_memory_reserve_bytes = $11,
    git_mirror = $12,
    artifacts_mirror = $13,
    image_mirror = $14,
    node_mirror_client_id = $15,
    node_mirror_client_secret = $16,
    node_mirror_git_reset_generation = $17,
    node_mirror_git_reset_at = $18,
    node_mirror_artifacts_reset_generation = $19,
    node_mirror_artifacts_reset_at = $20,
    node_mirror_images_reset_generation = $21,
    node_mirror_images_reset_at = $22,
    max_release_memory = $23,
    host_cleanup = $24
where id = $1
returning *;

-- name: RenameTarget :exec
update target set name = $2 where id = $1;

-- name: UpdateTargetHello :one
update target set
    slots_reported = $2,
    slots_total = $3,
    slots_by_memory = $4,
    runner_version = $5,
    capabilities = $6,
    credential_volume = coalesce($7, credential_volume),
    last_seen_at = $8
where id = $1
returning *;

-- name: UpdateTargetSeen :exec
update target set last_seen_at = $2 where id = $1;

-- name: UpdateTargetDroppedAt :exec
update target set dropped_at = $2 where id = $1;

-- name: UpdateTargetLogin :one
update target set
    login_claude = $2,
    login_kimi = $3,
    login_checked_at = $4,
    credential_volume = coalesce($5, credential_volume),
    login_read_at = $6,
    login_unanswered_since = $7,
    login_agy = $8
where id = $1
returning *;

-- name: UpdateTargetHealth :one
update target set
    last_health_check_ok = $2,
    last_health_check_at = $3,
    health = $4
where id = $1
returning *;

-- name: UpdateTargetQuarantine :one
update target set
    quarantined_at = $2,
    quarantine_reason = $3,
    unstarted_lease_id = $4,
    unstarted_lease_granted_at = $5,
    unstarted_lease_at = $6
where id = $1
returning *;

-- name: UpdateTargetGreenlight :one
update target set
    quarantined_at = null,
    quarantine_reason = null,
    unstarted_lease_id = null,
    unstarted_lease_granted_at = null,
    unstarted_lease_at = null
where id = $1
returning *;

-- name: UpdateTargetMemory :one
update target set
    node_oom_kills = $2,
    kernel_oom_kills = $3,
    memory_max_bytes = $4,
    memory_total_bytes = $5,
    builder_memory_bytes = $6,
    builder_concurrent_builds = $7,
    memory_available_bytes = $8,
    swap_total_bytes = $9,
    swap_free_bytes = $10,
    memory_pressure_full_avg300 = $11,
    memory_reported_at = $12,
    slots_total = $13,
    slots_by_memory = $14
where id = $1
returning *;

-- name: UpdateTargetCpu :exec
update target set
    cpu_count = $2,
    cpu_load = $3
where id = $1;

-- name: UpdateTargetRegistrationToken :one
update target set
    registration_token_id = $2,
    registration_token_subject = $3
where id = $1
returning *;

-- name: UpdateTargetRegistered :one
update target set
    client_id = $2,
    registration_token_id = null,
    registration_token_subject = null,
    capabilities = coalesce($3, capabilities),
    registered_at = $4,
    quarantined_at = coalesce(quarantined_at, $5),
    quarantine_reason = case when quarantined_at is null then $6 else quarantine_reason end
where id = $1
returning *;

-- name: UpdateTargetSlotsTotal :one
update target set
    slots_total = $2,
    slots_by_memory = $3
where id = $1
returning *;

-- name: DeleteTarget :exec
delete from target where id = $1;

-- name: UpdateTargetOnboardingToken :exec
update target set
    onboarding_token_id = $2
where id = $1;

-- name: UpdateTargetRunnerImage :one
update target set
    runner_image = $2
where id = $1
returning *;

-- name: UpdateTargetNodeMirrorImage :one
update target set
    node_mirror_image = $2
where id = $1
returning *;

-- name: GetTargetByRegistrationSubject :one
select * from target where registration_token_subject = $1;

-- The images a target's containers use (qits-5448). A list asked for earlier never replaces a later one.
-- name: UpsertTargetImagesInUse :exec
insert into target_images_in_use (target_id, images, digests, unnamed, read_at)
values ($1, $2, $3, $4, $5)
on conflict (target_id) do update
    set images = excluded.images, digests = excluded.digests, unnamed = excluded.unnamed, read_at = excluded.read_at
    where target_images_in_use.read_at <= excluded.read_at;

-- name: ListTargetImagesInUse :many
select * from target_images_in_use;
