-- qits-5338: the commands qits-release ran in its leases. Its steps run in a step daemon in the lease's
-- container now, and the version before this one neither reads nor writes the table, so a rollback to it
-- does not need it. Nothing references it; its foreign key to lease goes with it.
drop table lease_exec;
