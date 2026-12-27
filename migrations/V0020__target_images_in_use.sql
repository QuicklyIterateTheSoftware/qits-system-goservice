-- qits-5448: the images of the platform's own registry that a target's containers use, as its runner
-- last listed them, whoever started the containers.
--
-- The registry gc deletes every tag nothing keeps. A target that is not connected cannot be asked, so
-- its last list is kept here, without a limit in time: it goes with the target. A target without a
-- row was never read. images are "<repository>/<image>:<tag>" without the registry host; unnamed is
-- how many images in use have no tag at all on the node, so that no pin can name them.
create table target_images_in_use (
    target_id uuid primary key references target (id) on delete cascade,
    images    text[] not null,
    unnamed   integer not null,
    read_at   timestamptz not null
);
