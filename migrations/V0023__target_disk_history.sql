-- qits-5566: the history of every target's free disk (qits-4266), which was only in the events log.
--
-- One row per target and five minutes: at is the start of the interval, the figures are those of the
-- report with the least free bytes in it. An interval in which the target sent nothing has no row. The
-- service deletes rows after 10 days; a deleted target takes its rows with it.
create table target_disk_history (
    target_id         uuid        not null references target (id) on delete cascade,
    at                timestamptz not null,
    lowest_free_bytes bigint      not null,
    total_bytes       bigint      not null,
    primary key (target_id, at)
);
