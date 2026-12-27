-- name: RecordTargetDiskLow :exec
-- Keeps the lowest figure of the interval, also over a restart. A target that is gone gets no row.
insert into target_disk_history (target_id, at, lowest_free_bytes, total_bytes)
select t.id, sqlc.arg('at')::timestamptz, sqlc.arg('lowest_free_bytes')::bigint, sqlc.arg('total_bytes')::bigint
from target t where t.id = sqlc.arg('target_id')::uuid
on conflict (target_id, at) do update set
    lowest_free_bytes = excluded.lowest_free_bytes,
    total_bytes = excluded.total_bytes
where excluded.lowest_free_bytes < target_disk_history.lowest_free_bytes;

-- name: ListTargetDiskHistory :many
select * from target_disk_history where target_id = $1 and at >= $2 order by at;

-- name: DeleteOldTargetDiskHistory :exec
delete from target_disk_history where at < $1;
