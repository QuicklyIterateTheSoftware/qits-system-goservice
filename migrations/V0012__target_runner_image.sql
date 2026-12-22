-- qits-4294: a target's own runner image, the per-target runner pin.
--
-- Null (every target's until an operator says otherwise) means the target follows the service pin,
-- SYSTEM_RUNNER in Dockerfile.pins (or QITS_SYSTEM_TARGETS_RUNNER_PIN), which qits-maintenance keeps
-- bumping. Set, it is a full image reference of the same repository, <registry>/qits/qits-system-runner:<tag>,
-- and the target's runner is held to that tag instead: its Hello is answered with Upgrade (and the Ack
-- drains it) only when it runs another. Clearing it rolls the target back to the service pin.
alter table target
    add column runner_image text;
alter table target add constraint ck_target_runner_image_not_blank
    check (runner_image is null or btrim(runner_image) <> '');
