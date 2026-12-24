-- qits-5049: a target's own node mirror image, the per-target mirror pin.
--
-- Null (every target's until an operator says otherwise) means the target follows the service pin,
-- MIRROR_NODE in Dockerfile.pins (or QITS_SYSTEM_TARGETS_MIRROR_NODE_IMAGE and ..._IMAGE_VERSION), which
-- qits-maintenance keeps bumping. Set, it is a full image reference, <registry>/qits/qits-mirror-node:<tag>
-- (the Java mirror) or <registry>/qits/qits-mirror-node-go:<tag> (the Go one), and is the
-- nodeMirror.image of the target's Ack instead. Clearing it returns the target to the service pin.
alter table target
    add column node_mirror_image text;
alter table target add constraint ck_target_node_mirror_image_not_blank
    check (node_mirror_image is null or btrim(node_mirror_image) <> '');
