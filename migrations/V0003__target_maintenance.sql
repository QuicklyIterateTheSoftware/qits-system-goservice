-- qits-3705: a target's maintenance windows. While one is active the target takes no new lease of
-- any type; its running leases drain (or, for an ad hoc window set with leases END, are ended once
-- when it starts), and its reads say MAINTENANCE beside connected.
--
-- The ad hoc window is one per target, on the row: from maintenance_starts_at (the time it was set
-- when none was given) to maintenance_until (null: until cleared by hand). maintenance_leases is
-- DRAIN or END; maintenance_leases_ended_at is when an END window's leases were ended, so that is
-- done once. maintenance_announced_at is the start of the window whose TargetMaintenanceStarted went
-- out, null while none is announced: the next sweep that finds no window active announces its end.
alter table target add column maintenance_starts_at timestamptz;
alter table target add column maintenance_until timestamptz;
alter table target add column maintenance_reason text;
alter table target add column maintenance_leases text;
alter table target add column maintenance_set_by text;
alter table target add column maintenance_set_at timestamptz;
alter table target add column maintenance_leases_ended_at timestamptz;
alter table target add column maintenance_announced_at timestamptz;

-- The recurring windows, several per target: on each of `days` (ISO day numbers 1 = Monday .. 7 =
-- Sunday, comma-separated) from start_time to end_time, local time in `zone` (an IANA id). An
-- end_time at or before start_time ends on the next day; equal is a whole day. They always drain.
create table target_maintenance_schedule (
    id          uuid primary key,
    target_id   uuid not null references target (id) on delete cascade,
    days        text not null,
    start_time  time not null,
    end_time    time not null,
    zone        text not null,
    reason      text,
    created_by  text not null,
    created_at  timestamptz not null
);

create index target_maintenance_schedule_target on target_maintenance_schedule (target_id);
