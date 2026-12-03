-- name: ListResources :many
SELECT id, name, enabled, time_zone, attributes
FROM bookingms.resources
WHERE enabled = sqlc.arg(enabled)
ORDER BY id
LIMIT sqlc.arg(page_size)::integer OFFSET sqlc.arg(page_offset)::bigint;

-- name: GetResource :one
SELECT id, name, enabled, time_zone,
       cancellation_notice_seconds, min_duration_seconds, max_duration_seconds, slot_duration_seconds,
       external_ref_system, external_ref_id, attributes, version, created_at, updated_at
FROM bookingms.resources
WHERE id = sqlc.arg(id);

-- name: GetResourceForUpdate :one
SELECT id, name, enabled, time_zone,
       cancellation_notice_seconds, min_duration_seconds, max_duration_seconds, slot_duration_seconds,
       external_ref_system, external_ref_id, attributes, version, created_at, updated_at
FROM bookingms.resources
WHERE id = sqlc.arg(id)
FOR UPDATE;

-- name: InsertResource :one
INSERT INTO bookingms.resources (
    id, name, enabled, time_zone,
    cancellation_notice_seconds, min_duration_seconds, max_duration_seconds, slot_duration_seconds,
    external_ref_system, external_ref_id, attributes, version, created_at, updated_at
) VALUES (
    sqlc.arg(id), sqlc.arg(name), sqlc.arg(enabled), sqlc.arg(time_zone),
    sqlc.arg(cancellation_notice_seconds), sqlc.arg(min_duration_seconds), sqlc.arg(max_duration_seconds), sqlc.arg(slot_duration_seconds),
    sqlc.arg(external_ref_system), sqlc.arg(external_ref_id), sqlc.arg(attributes), 1, sqlc.arg(created_at), sqlc.arg(updated_at)
)
RETURNING id, name, enabled, time_zone,
          cancellation_notice_seconds, min_duration_seconds, max_duration_seconds, slot_duration_seconds,
          external_ref_system, external_ref_id, attributes, version, created_at, updated_at;

-- name: UpdateResource :one
UPDATE bookingms.resources
SET name = sqlc.arg(name),
    enabled = sqlc.arg(enabled),
    time_zone = sqlc.arg(time_zone),
    cancellation_notice_seconds = sqlc.arg(cancellation_notice_seconds),
    min_duration_seconds = sqlc.arg(min_duration_seconds),
    max_duration_seconds = sqlc.arg(max_duration_seconds),
    slot_duration_seconds = sqlc.arg(slot_duration_seconds),
    external_ref_system = sqlc.arg(external_ref_system),
    external_ref_id = sqlc.arg(external_ref_id),
    attributes = sqlc.arg(attributes),
    version = version + 1,
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id) AND version = sqlc.arg(expected_version)
RETURNING id, name, enabled, time_zone,
          cancellation_notice_seconds, min_duration_seconds, max_duration_seconds, slot_duration_seconds,
          external_ref_system, external_ref_id, attributes, version, created_at, updated_at;

-- name: ListScheduleRules :many
SELECT id, resource_id, day_of_week, start_local_time, end_local_time
FROM bookingms.resource_schedule_rules
WHERE resource_id = sqlc.arg(resource_id)
ORDER BY day_of_week ASC, start_local_time ASC, id ASC;

-- name: DeleteScheduleRules :exec
DELETE FROM bookingms.resource_schedule_rules
WHERE resource_id = sqlc.arg(resource_id);

-- name: InsertScheduleRule :exec
INSERT INTO bookingms.resource_schedule_rules (
    id, resource_id, day_of_week, start_local_time, end_local_time
) VALUES (
    sqlc.arg(id), sqlc.arg(resource_id), sqlc.arg(day_of_week), sqlc.arg(start_local_time), sqlc.arg(end_local_time)
);

-- name: ListClosures :many
SELECT id, resource_id, start_at, end_at, reason, created_at
FROM bookingms.resource_closures
WHERE resource_id = sqlc.arg(resource_id)
ORDER BY start_at ASC, id ASC;

-- name: ListOverlappingClosures :many
SELECT id, resource_id, start_at, end_at, reason, created_at
FROM bookingms.resource_closures
WHERE resource_id = sqlc.arg(resource_id)
  AND start_at < sqlc.arg(range_to)
  AND end_at > sqlc.arg(range_from)
ORDER BY start_at ASC, id ASC;

-- name: InsertClosure :one
INSERT INTO bookingms.resource_closures (
    id, resource_id, start_at, end_at, reason, created_at
) VALUES (
    sqlc.arg(id), sqlc.arg(resource_id), sqlc.arg(start_at), sqlc.arg(end_at), sqlc.arg(reason), sqlc.arg(created_at)
)
RETURNING id, resource_id, start_at, end_at, reason, created_at;

-- name: DeleteClosure :execrows
DELETE FROM bookingms.resource_closures
WHERE id = sqlc.arg(id) AND resource_id = sqlc.arg(resource_id);
