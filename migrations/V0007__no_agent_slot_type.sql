-- qits-4213: the AGENT slot type is removed. qits-agents is retired (Wave 8): nothing leases AGENT
-- any more, so its rows, its reservation and its maximum go with it.
--
-- lease: every AGENT lease goes, whatever its state. A live one is ended this way too: the
-- runner's estate no longer lists it, so the runner removes its container. lease_exec rows go with
-- their lease (on delete cascade).
delete from lease where slot_type = 'AGENT';
alter table lease drop constraint if exists lease_slot_type_check;
alter table lease add constraint lease_slot_type_check
    check (slot_type in ('WORKSPACE', 'DESK', 'RELEASE', 'IMAGE_BUILD'));

-- warm_image: AGENT's warm image goes.
delete from warm_image where slot_type = 'AGENT';
alter table warm_image drop constraint if exists warm_image_slot_type_check;
alter table warm_image add constraint warm_image_slot_type_check
    check (slot_type in ('WORKSPACE', 'DESK', 'RELEASE', 'IMAGE_BUILD'));

-- target: the AGENT reservation and maximum go.
alter table target drop constraint if exists ck_target_reservations;
alter table target drop constraint if exists ck_target_maximums;
alter table target drop column if exists reserved_agent;
alter table target drop column if exists max_agent;
alter table target add constraint ck_target_reservations check (
    reserved_workspace >= 0 and reserved_desk >= 0);
alter table target add constraint ck_target_maximums check (
    (max_workspace is null or max_workspace >= 0)
    and (max_desk is null or max_desk >= 0));
