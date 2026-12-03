-- name: InsertAuditLog :exec
INSERT INTO bookingms.audit_log (
    id, occurred_at, actor_issuer, actor_subject,
    action, entity_type, entity_id, request_id, details
) VALUES (
    sqlc.arg(id), sqlc.arg(occurred_at), sqlc.arg(actor_issuer), sqlc.arg(actor_subject),
    sqlc.arg(action), sqlc.arg(entity_type), sqlc.arg(entity_id), sqlc.arg(request_id), sqlc.arg(details)
);

-- name: ListAuditLogsByEntity :many
SELECT id, occurred_at, actor_issuer, actor_subject,
       action, entity_type, entity_id, request_id, details
FROM bookingms.audit_log
WHERE entity_type = sqlc.arg(entity_type)
  AND entity_id = sqlc.arg(entity_id)
ORDER BY occurred_at ASC, id ASC;
