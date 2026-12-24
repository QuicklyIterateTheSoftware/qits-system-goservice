-- qits-4856: the DESK slot type is removed. Since qits-4851 a project's own agents run in reserved
-- WORKSPACE leases, and nothing asks for a DESK lease any more. The pool a target keeps apart for
-- those leases keeps its name and its columns: reserved_desk and max_desk.
--
-- lease: only the ENDED ones go, and their lease_exec rows with them (on delete cascade). A DESK
-- lease in any other state still has a container: the migration fails then, and nothing is deleted.
do $$
declare live text;
begin
    select string_agg(id || ' (' || state || ')', ', ') into live
        from lease where slot_type = 'DESK' and state <> 'ENDED';
    if live is not null then
        raise exception 'DESK leases that are not ENDED: %. End them first; nothing was deleted.', live;
    end if;
end $$;
delete from lease where slot_type = 'DESK' and state = 'ENDED';
alter table lease drop constraint if exists lease_slot_type_check;
alter table lease add constraint lease_slot_type_check
    check (slot_type in ('WORKSPACE', 'RELEASE', 'IMAGE_BUILD', 'ADHOC'));

-- The warm image nothing moved any more since qits-4856, and a release of it still queued.
delete from warm_image where slot_type = 'DESK';
alter table warm_image drop constraint if exists warm_image_slot_type_check;
alter table warm_image add constraint warm_image_slot_type_check
    check (slot_type in ('WORKSPACE', 'RELEASE', 'IMAGE_BUILD'));

delete from warm_image_pending_release where slot_type = 'DESK';
alter table warm_image_pending_release drop constraint if exists warm_image_pending_release_slot_type_check;
alter table warm_image_pending_release add constraint warm_image_pending_release_slot_type_check
    check (slot_type in ('WORKSPACE', 'RELEASE', 'IMAGE_BUILD'));
