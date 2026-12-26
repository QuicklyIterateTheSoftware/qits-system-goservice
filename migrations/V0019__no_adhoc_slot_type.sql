-- qits-5350: the ADHOC slot type is removed. qits-workspaces keeps the leases of the workspaces that
-- run on a person's own machine itself.
--
-- lease: only the ENDED ones go, and their lease_exec rows with them (on delete cascade). target_audit
-- names a lease and does not hang on it: its rows stay. An ADHOC lease in any other state is a person's
-- workspace that may still run on their machine: the migration fails then, and nothing is deleted.
do $$
declare live text;
begin
    select string_agg(id || ' (' || state || ')', ', ') into live
        from lease where slot_type = 'ADHOC' and state <> 'ENDED';
    if live is not null then
        raise exception 'ADHOC leases that are not ENDED: %. A person''s running workspace may hang on each. End them first; nothing was deleted.', live;
    end if;
end $$;
delete from lease where slot_type = 'ADHOC' and state = 'ENDED';
alter table lease drop constraint if exists lease_slot_type_check;
alter table lease add constraint lease_slot_type_check
    check (slot_type in ('WORKSPACE', 'RELEASE', 'IMAGE_BUILD'));

-- What V0013 added for them. No other type ever had a value in these columns (ck_lease_adhoc,
-- ck_lease_claim).
drop index ix_lease_adhoc_claimed;
alter table lease drop constraint ck_lease_claim;
alter table lease drop constraint ck_lease_adhoc;
alter table lease drop column holder;
alter table lease drop column host;
alter table lease drop column claimant;
alter table lease drop column claimed_at;
alter table lease drop column last_report_at;
