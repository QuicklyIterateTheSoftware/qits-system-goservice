-- qits-4151: preserve a release request's queue position (run_started_at)
-- across volume yields and relocations.
--
-- work_volume.created_at records when the current volume was held on its target
-- (used for provision grace and mounted-lease checks). run_started_at records
-- when this work_key's run first entered a node (kept across purges in
-- release_request_peak), so yielding a node and re-holding a volume later keeps
-- the request's original queue spot instead of pushing it behind newer requests.
alter table work_volume
    add column run_started_at timestamptz;

alter table release_request_peak
    add column run_started_at timestamptz;
