-- qits-4309: desks run the workspace image (qits/workspace) since qits-4214, and qits-projects-daemon,
-- which released qits/project-agent, is retired. qits/workspace releases now warm both the WORKSPACE and
-- the DESK slot, but the warm-images consumer moves a slot only when a release arrives, so the DESK row
-- would hold qits/project-agent until the next qits/workspace release. The WORKSPACE row already holds the
-- newest qits/workspace (the qits-4286 replay put it there), so the DESK row takes it now. A DESK row that
-- already holds the same or a newer qits/workspace is left alone: a slot only moves forward.
insert into warm_image (slot_type, package_name, version, image, updated_at, causation_id)
select 'DESK', w.package_name, w.version, w.image, now(), w.causation_id
from warm_image w
where w.slot_type = 'WORKSPACE'
  and w.package_name = 'qits/workspace'
on conflict (slot_type) do update
set package_name = excluded.package_name,
    version      = excluded.version,
    image        = excluded.image,
    updated_at   = excluded.updated_at,
    causation_id = excluded.causation_id
where warm_image.package_name <> excluded.package_name
   or (warm_image.version ~ '^[0-9]+(\.[0-9]+)*$'
       and excluded.version ~ '^[0-9]+(\.[0-9]+)*$'
       and string_to_array(warm_image.version, '.')::bigint[] < string_to_array(excluded.version, '.')::bigint[]);

-- A queued qits/project-agent release would put the retired image back on the DESK slot at the next flush.
delete from warm_image_pending_release where package_name = 'qits/project-agent';
