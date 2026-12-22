-- qits-4754: an ADHOC lease runs on a person's own machine, under their own Docker. No target gets
-- it and no quota counts it.
--
-- holder is the person it is for: the subject of their token. host and claimant are the machine and
-- the CLI installation that claimed it; the claimant is never shown. ck_lease_release_memory
-- already refuses release memory for it.
alter table lease drop constraint if exists lease_slot_type_check;
alter table lease add constraint lease_slot_type_check
    check (slot_type in ('WORKSPACE', 'DESK', 'RELEASE', 'IMAGE_BUILD', 'ADHOC'));

alter table lease add column holder text;
alter table lease add column host text;
alter table lease add column claimant text;
alter table lease add column claimed_at timestamptz;
alter table lease add column last_report_at timestamptz;

alter table lease add constraint ck_lease_adhoc check (
    (slot_type = 'ADHOC' and holder is not null
        and target_id is null and pin_target_id is null and avoid_target_id is null)
    or (slot_type <> 'ADHOC' and holder is null and claimant is null));

alter table lease add constraint ck_lease_claim check (
    (claimant is null and host is null and claimed_at is null and last_report_at is null)
    or (claimant is not null and host is not null and claimed_at is not null and last_report_at is not null));

-- The sweep that ends a claimed lease no CLI reports on.
create index ix_lease_adhoc_claimed on lease (last_report_at)
    where slot_type = 'ADHOC' and state in ('GRANTED', 'RUNNING', 'ENDING');
