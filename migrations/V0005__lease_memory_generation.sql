-- qits-3983: a reported memory limit counts only for the memory generation it applied.
--
-- A RELEASE lease's container limit is pushed to its runner in the estate and applied seconds
-- later; the runner reports the limit it inspected as memoryLimitBytes. A bare number cannot tell
-- a stale report from an applied one: a shrink to idle followed at once by a growth back to the
-- old size reads as applied while the runner still reports the pre-shrink limit, and a command
-- then starts before the runner has gone through idle and back.
--
-- memory_generation: bumped each time the limit the estate asks for changes on a GRANTED or
-- RUNNING lease, and sent with the estate entry as memoryGeneration.
-- memory_limit_generation: the memoryGeneration the runner's last reported memory_limit_bytes was
-- applied for; null when the runner reports none (an older runner), which keeps the legacy reading.
alter table lease add column memory_generation bigint not null default 0;
alter table lease add column memory_limit_generation bigint;
