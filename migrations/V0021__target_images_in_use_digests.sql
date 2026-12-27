-- qits-5448: the same images by digest, as "<repository>/<image>@sha256:<hex>". A container started by
-- digest leaves no tag on the node, and the tag of a running one may have moved in the registry.
--
-- A column of its own, not more entries in images: the version before this one reads that column too, and
-- the registry gc would refuse its whole answer for an entry that is not a tag. That version leaves
-- digests as they are.
alter table target_images_in_use add column digests text[] not null default '{}';
