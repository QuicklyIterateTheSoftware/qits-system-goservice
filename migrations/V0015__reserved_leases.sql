-- A WORKSPACE lease may ask for reserved capacity (qits-4851): it counts on the slots a target
-- reserves apart from its other workspaces, which no plain WORKSPACE lease may take. Until the DESK
-- slot type goes (qits-4856) those are the target's DESK reservation, shared with DESK leases.

alter table lease add column reserved boolean not null default false;
alter table lease add constraint ck_lease_reserved check (not reserved or slot_type = 'WORKSPACE');
