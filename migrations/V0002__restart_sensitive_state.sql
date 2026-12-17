-- qits-4040: Persist restart-sensitive target state in PostgreSQL.
--
-- 1. target.dropped_at: records when a target's last runner WebSocket disconnected (cleared on
--    reconnect) so the absent-deadline and offline-grace clocks survive service restarts instead
--    of resetting to process boot time.
-- 2. login_issue_sighting: records first-sighting timestamps for missing/dead harness sign-ins so
--    service restarts do not reset the login-issues.confirm confirmation window before filing.

alter table target add column dropped_at timestamptz;

create table login_issue_sighting (
    subject          text not null,
    harness          text not null,
    first_reading_at timestamptz not null,
    first_pass_at    timestamptz not null,
    primary key (subject, harness)
);
