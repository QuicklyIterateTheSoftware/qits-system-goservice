-- Consolidated qits-system database schema (V1-V32 from qits-system-service).

create table target (
    id                                     uuid primary key,
    name                                   text not null,
    description                            text,
    slots_total                            int not null default 0,
    reserved_ci                            int not null default 0,
    reserved_workspace                     int not null default 0,
    reserved_desk                          int not null default 0,
    reserved_agent                         int not null default 0,
    max_ci                                 int,
    max_workspace                          int,
    max_desk                               int,
    max_agent                              int,
    slots_reported                         int,
    slots_setting                          int,
    slots_by_memory                        int,
    capabilities                           jsonb,
    credential_volume                      text,
    login_claude                           text check (login_claude in ('PRESENT', 'ABSENT', 'UNKNOWN')),
    login_kimi                             text check (login_kimi in ('PRESENT', 'ABSENT', 'UNKNOWN')),
    login_checked_at                       timestamptz,
    registration_token_id                  text,
    registration_token_subject             text,
    client_id                              text,
    quarantined_at                         timestamptz,
    quarantine_reason                      text,
    last_health_check_at                   timestamptz,
    last_health_check_ok                   boolean,
    health                                 jsonb,
    runner_version                         text,
    registered_at                          timestamptz,
    last_seen_at                           timestamptz,
    created_at                             timestamptz not null,
    causation_id                           uuid,
    dialback_failures                      int not null default 0,
    dialback_failed_at                     timestamptz,
    node_oom_kills                         bigint,
    kernel_oom_kills                       bigint,
    memory_max_bytes                       bigint,
    memory_reported_at                     timestamptz,
    memory_total_bytes                     bigint,
    builder_memory_bytes                   bigint,
    builder_concurrent_builds              int,
    node_memory_reserve_bytes              bigint,
    memory_available_bytes                 bigint,
    swap_total_bytes                       bigint,
    swap_free_bytes                        bigint,
    memory_pressure_full_avg300            double precision,
    git_mirror                             boolean not null default false,
    node_mirror_client_id                  text,
    node_mirror_client_secret              text,
    node_mirror_git_reset_generation       bigint not null default 0,
    node_mirror_git_reset_at               timestamptz,
    artifacts_mirror                       boolean not null default false,
    node_mirror_artifacts_reset_generation bigint not null default 0,
    node_mirror_artifacts_reset_at         timestamptz,
    image_mirror                           boolean not null default false,
    node_mirror_images_reset_generation    bigint not null default 0,
    node_mirror_images_reset_at            timestamptz,
    max_release_memory                     int,
    unstarted_lease_id                     uuid,
    unstarted_lease_granted_at             timestamptz,
    unstarted_lease_at                     timestamptz,
    cpu_count                              int,
    cpu_load                               double precision,
    constraint uq_target_name unique (name),
    constraint ck_target_reservations check (
        reserved_ci >= 0 and reserved_workspace >= 0 and reserved_desk >= 0 and reserved_agent >= 0),
    constraint ck_target_maximums check (
        (max_ci is null or max_ci >= 0)
        and (max_workspace is null or max_workspace >= 0)
        and (max_desk is null or max_desk >= 0)
        and (max_agent is null or max_agent >= 0)),
    constraint ck_target_release_memory check (
        max_release_memory is null or max_release_memory >= 0)
);

create unique index uq_target_client_id on target (client_id) where client_id is not null;

create table lease (
    id                         uuid primary key,
    slot_type                  text not null check (slot_type in ('CI', 'WORKSPACE', 'DESK', 'AGENT', 'RELEASE', 'IMAGE_BUILD')),
    owner_app                  text not null,
    owner_ref                  text not null,
    project_id                 uuid,
    work_key                   text,
    pin_target_id              uuid,
    avoid_target_id            uuid,
    builds                     boolean not null default false,
    target_id                  uuid references target (id) on delete set null,
    priority                   int not null default 0,
    state                      text not null check (state in ('QUEUED', 'GRANTED', 'RUNNING', 'EXITED', 'FAILED', 'ENDING', 'ENDED')),
    spec                       jsonb not null,
    spec_hash                  text,
    adopt                      jsonb,
    exit_code                  int,
    detail                     text,
    requested_at               timestamptz not null,
    granted_at                 timestamptz,
    started_at                 timestamptz,
    ended_at                   timestamptz,
    ending_since               timestamptz,
    ending_nudged_at           timestamptz,
    causation_id               uuid,
    oom_kills                  bigint,
    oom_events                 bigint,
    memory_peak_bytes          bigint,
    oom_killed                 boolean,
    resolvers                  jsonb not null default '[]'::jsonb,
    resolvers_stale            boolean not null default false,
    generation                 bigint not null default 0,
    release_memory             int,
    release_memory_requested   int,
    release_memory_requested_at timestamptz,
    memory_limit_bytes         bigint,
    role                       text,
    repository                 text,
    image_build                jsonb,
    digest                     text,
    constraint ck_lease_release_memory check (
        (slot_type in ('RELEASE', 'IMAGE_BUILD') and release_memory is not null and release_memory >= 0)
        or (slot_type not in ('RELEASE', 'IMAGE_BUILD') and release_memory is null)),
    constraint ck_lease_release_memory_requested check (
        release_memory_requested is null
        or (slot_type = 'RELEASE' and release_memory_requested >= 0)),
    constraint ck_lease_role check (
        role is null or (role = 'PREPARER' and slot_type = 'RELEASE')),
    constraint ck_lease_image_build check (
        (slot_type = 'IMAGE_BUILD' and image_build is not null)
        or (slot_type <> 'IMAGE_BUILD' and image_build is null))
);

create unique index uq_lease_live_owner_ref on lease (owner_app, owner_ref) where state <> 'ENDED';
create index ix_lease_state on lease (state, priority desc, requested_at);
create index ix_lease_target on lease (target_id) where target_id is not null;
create index ix_lease_growing on lease (state) where release_memory_requested is not null;

create table work_volume (
    owner_app           text not null,
    work_key            text not null,
    target_id           uuid not null,
    volume_name         text not null,
    created_at          timestamptz not null,
    purge_requested_at  timestamptz,
    peak_release_memory int not null default 0,
    lost_at             timestamptz,
    lost_detail         text,
    primary key (owner_app, work_key)
);

create index ix_work_volume_target on work_volume (target_id);

create table lost_work_volume (
    target_id   uuid not null references target (id) on delete cascade,
    volume_name text not null,
    owner_app   text not null,
    work_key    text not null,
    lost_at     timestamptz not null,
    primary key (target_id, volume_name)
);

create table release_request_peak (
    owner_app           text not null,
    work_key            text not null,
    target_id           uuid not null,
    peak_release_memory int not null,
    purged_at           timestamptz not null,
    primary key (owner_app, work_key)
);

create index release_request_peak_purged_at on release_request_peak (purged_at desc);

create table target_audit (
    id        uuid primary key,
    at        timestamptz not null,
    actor     text not null,
    roles     text not null,
    target_id uuid,
    lease_id  uuid,
    operation text not null,
    resource  text,
    args      jsonb,
    outcome   text not null,
    detail    text
);

create index target_audit_target_at on target_audit (target_id, at desc);

create table warm_image (
    slot_type    text primary key check (slot_type in ('CI', 'WORKSPACE', 'DESK', 'AGENT', 'RELEASE', 'IMAGE_BUILD')),
    package_name text not null,
    version      text not null,
    image        text not null,
    updated_at   timestamptz not null,
    causation_id uuid
);

create table login_issue (
    id          uuid primary key,
    subject     text not null,
    harness     text not null,
    target_id   uuid,
    target_name text not null,
    issue       text not null,
    opened_at   timestamptz not null,
    resolved_at timestamptz,
    resolution  text
);

create unique index login_issue_open on login_issue (subject, harness) where resolved_at is null;

create table lease_exec (
    id         uuid primary key,
    lease_id   uuid not null references lease (id) on delete cascade,
    work_key   text,
    argv       jsonb not null,
    env_keys   jsonb not null,
    secret_env boolean not null,
    workdir    text,
    start_key  text,
    state      text not null check (state in ('RUNNING', 'EXITED', 'FAILED', 'CANCELLED')),
    exit_code  int,
    oom_killed boolean,
    detail     text,
    created_at timestamptz not null,
    started_at timestamptz,
    ended_at   timestamptz
);

create index ix_lease_exec_lease on lease_exec (lease_id, created_at);
create unique index ux_lease_exec_start_key on lease_exec (lease_id, start_key) where start_key is not null;

create table release_preparer (
    id         int primary key check (id = 1),
    owner_app  text not null,
    spec       jsonb not null,
    spec_hash  text not null,
    updated_at timestamptz not null
);
