-- qits-4286: SoftwareReleases of a warm slot image that arrived while the warm-images consumer was
-- still catching up. The consumer system.targets.warm-images-v2 replays the log from the epoch; writing
-- each replayed release to warm_image in turn would walk every slot through every past image, and an
-- estate pushed meanwhile would have its runners pull images long gone from the registry. A replayed
-- release lands here instead, one row per slot type holding the newest version seen, and the rows move
-- to warm_image once the consumer has reached the head of the log.
create table warm_image_pending_release (
    slot_type    text primary key check (slot_type in ('WORKSPACE', 'DESK', 'RELEASE', 'IMAGE_BUILD')),
    package_name text not null,
    version      text not null,
    queued_at    timestamptz not null,
    causation_id uuid
);
