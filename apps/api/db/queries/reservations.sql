-- name: ListPersonalReservations :many
SELECT id, resource_id, responsible_issuer, responsible_subject,
       start_at, end_at, status, attributes, cancellation_notice_seconds,
       version, created_at, updated_at
FROM bookingms.reservations
WHERE responsible_issuer = sqlc.arg(responsible_issuer)
  AND responsible_subject = sqlc.arg(responsible_subject)
  AND (sqlc.narg(resource_id)::uuid IS NULL OR resource_id = sqlc.narg(resource_id)::uuid)
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
  AND (sqlc.narg(range_from)::timestamptz IS NULL OR (start_at < sqlc.narg(range_to)::timestamptz AND end_at > sqlc.narg(range_from)::timestamptz))
ORDER BY start_at ASC, id ASC
LIMIT sqlc.arg(page_size)::integer OFFSET sqlc.arg(page_offset)::bigint;

-- name: ListAdminReservations :many
SELECT id, resource_id, responsible_issuer, responsible_subject,
       start_at, end_at, status, attributes, cancellation_notice_seconds,
       version, created_at, updated_at
FROM bookingms.reservations
WHERE (sqlc.narg(resource_id)::uuid IS NULL OR resource_id = sqlc.narg(resource_id)::uuid)
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
  AND (sqlc.narg(range_from)::timestamptz IS NULL OR (start_at < sqlc.narg(range_to)::timestamptz AND end_at > sqlc.narg(range_from)::timestamptz))
ORDER BY start_at ASC, id ASC
LIMIT sqlc.arg(page_size)::integer OFFSET sqlc.arg(page_offset)::bigint;

-- name: GetReservationByID :one
SELECT id, resource_id, responsible_issuer, responsible_subject,
       start_at, end_at, status, attributes, cancellation_notice_seconds,
       version, created_at, updated_at
FROM bookingms.reservations
WHERE id = sqlc.arg(id);

-- name: GetReservationByOwner :one
SELECT id, resource_id, responsible_issuer, responsible_subject,
       start_at, end_at, status, attributes, cancellation_notice_seconds,
       version, created_at, updated_at
FROM bookingms.reservations
WHERE id = sqlc.arg(id)
  AND responsible_issuer = sqlc.arg(responsible_issuer)
  AND responsible_subject = sqlc.arg(responsible_subject);

-- name: GetReservationByOwnerForUpdate :one
SELECT id, resource_id, responsible_issuer, responsible_subject,
       start_at, end_at, status, attributes, cancellation_notice_seconds,
       version, created_at, updated_at
FROM bookingms.reservations
WHERE id = sqlc.arg(id)
  AND responsible_issuer = sqlc.arg(responsible_issuer)
  AND responsible_subject = sqlc.arg(responsible_subject)
FOR UPDATE;

-- name: ListConfirmedReservationsInRange :many
SELECT id, resource_id, start_at, end_at
FROM bookingms.reservations
WHERE resource_id = sqlc.arg(resource_id)
  AND status = 'confirmed'
  AND start_at < sqlc.arg(range_to)
  AND end_at > sqlc.arg(range_from)
ORDER BY start_at ASC, id ASC;

-- name: ListFutureConfirmedReservations :many
SELECT id, resource_id, start_at, end_at
FROM bookingms.reservations
WHERE resource_id = sqlc.arg(resource_id)
  AND status = 'confirmed'
  AND end_at > sqlc.arg(now_at)
ORDER BY start_at ASC, id ASC;

-- name: HasOverlappingConfirmedReservation :one
SELECT EXISTS (
    SELECT 1
    FROM bookingms.reservations
    WHERE resource_id = sqlc.arg(resource_id)
      AND status = 'confirmed'
      AND start_at < sqlc.arg(range_to)
      AND end_at > sqlc.arg(range_from)
      AND (sqlc.narg(exclude_id)::uuid IS NULL OR id <> sqlc.narg(exclude_id)::uuid)
) AS has_overlap;

-- name: InsertReservation :one
INSERT INTO bookingms.reservations (
    id, resource_id, responsible_issuer, responsible_subject,
    start_at, end_at, status, attributes, cancellation_notice_seconds,
    version, created_at, updated_at
) VALUES (
    sqlc.arg(id), sqlc.arg(resource_id), sqlc.arg(responsible_issuer), sqlc.arg(responsible_subject),
    sqlc.arg(start_at), sqlc.arg(end_at), 'confirmed', sqlc.arg(attributes), sqlc.arg(cancellation_notice_seconds),
    1, sqlc.arg(created_at), sqlc.arg(updated_at)
)
RETURNING id, resource_id, responsible_issuer, responsible_subject,
          start_at, end_at, status, attributes, cancellation_notice_seconds,
          version, created_at, updated_at;

-- name: UpdateReservation :one
UPDATE bookingms.reservations
SET resource_id = sqlc.arg(resource_id),
    start_at = sqlc.arg(start_at),
    end_at = sqlc.arg(end_at),
    attributes = sqlc.arg(attributes),
    version = version + 1,
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id)
  AND version = sqlc.arg(expected_version)
  AND status = 'confirmed'
RETURNING id, resource_id, responsible_issuer, responsible_subject,
          start_at, end_at, status, attributes, cancellation_notice_seconds,
          version, created_at, updated_at;

-- name: CancelReservation :one
UPDATE bookingms.reservations
SET status = 'cancelled',
    version = version + 1,
    updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id)
  AND version = sqlc.arg(expected_version)
  AND status = 'confirmed'
RETURNING id, resource_id, responsible_issuer, responsible_subject,
          start_at, end_at, status, attributes, cancellation_notice_seconds,
          version, created_at, updated_at;

-- name: GetIdempotencyKey :one
SELECT responsible_issuer, responsible_subject, idempotency_key, request_hash, reservation_id, created_at
FROM bookingms.idempotency_keys
WHERE responsible_issuer = sqlc.arg(responsible_issuer)
  AND responsible_subject = sqlc.arg(responsible_subject)
  AND idempotency_key = sqlc.arg(idempotency_key);

-- name: InsertIdempotencyKey :exec
INSERT INTO bookingms.idempotency_keys (
    responsible_issuer, responsible_subject, idempotency_key, request_hash, reservation_id, created_at
) VALUES (
    sqlc.arg(responsible_issuer), sqlc.arg(responsible_subject), sqlc.arg(idempotency_key),
    sqlc.arg(request_hash), sqlc.arg(reservation_id), sqlc.arg(created_at)
);
