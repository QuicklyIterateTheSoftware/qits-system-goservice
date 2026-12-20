-- qits-4262: a target's host cleanup scope, sent to its runner in every Estate as hostCleanup.
--
-- OWN (the default, and every target's until an operator says otherwise): the runner removes only
-- dangling images and build cache. NODE: it also removes unused unpinned images and anonymous unused
-- volumes, on a node the platform has to itself. People's own machines stay OWN.
alter table target
    add column host_cleanup text not null default 'OWN';
alter table target add constraint ck_target_host_cleanup
    check (host_cleanup in ('OWN', 'NODE'));
