-- qits-4010: the CI slot type is removed. It belonged to qits-ci, which is retired: nothing leases
-- CI any more, so its rows, its reservation, its maximum, the lease's builds flag and the dial-back
-- streak go with it. Java qits-system-service's V33 did the same; a database it handed over at V32
-- gets it here.
--
-- lease: every CI lease goes, whatever its state. A live one is ended this way too: the runner's
-- estate no longer lists it, so the runner removes its container. lease_exec rows go with their
-- lease (on delete cascade).
delete from lease where slot_type = 'CI';
alter table lease drop constraint if exists lease_slot_type_check;
alter table lease add constraint lease_slot_type_check
    check (slot_type in ('WORKSPACE', 'DESK', 'AGENT', 'RELEASE', 'IMAGE_BUILD'));
-- builds: kept only on a CI lease, read only to cap image-building CI leases.
alter table lease drop column if exists builds;

-- warm_image: CI's warm image goes.
delete from warm_image where slot_type = 'CI';
alter table warm_image drop constraint if exists warm_image_slot_type_check;
alter table warm_image add constraint warm_image_slot_type_check
    check (slot_type in ('WORKSPACE', 'DESK', 'AGENT', 'RELEASE', 'IMAGE_BUILD'));

-- target: the CI reservation and maximum, and the dial-back streak that only CI leases fed.
alter table target drop constraint if exists ck_target_reservations;
alter table target drop constraint if exists ck_target_maximums;
alter table target drop column if exists reserved_ci;
alter table target drop column if exists max_ci;
alter table target add constraint ck_target_reservations check (
    reserved_workspace >= 0 and reserved_desk >= 0 and reserved_agent >= 0);
alter table target add constraint ck_target_maximums check (
    (max_workspace is null or max_workspace >= 0)
    and (max_desk is null or max_desk >= 0)
    and (max_agent is null or max_agent >= 0));
alter table target drop column if exists dialback_failures;
alter table target drop column if exists dialback_failed_at;
