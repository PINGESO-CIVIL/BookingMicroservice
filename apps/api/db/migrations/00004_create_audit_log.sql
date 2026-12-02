-- +goose Up
CREATE TABLE bookingms.audit_log (
    id uuid PRIMARY KEY,
    occurred_at timestamptz NOT NULL DEFAULT now(),
    actor_issuer text NOT NULL CHECK (char_length(trim(actor_issuer)) > 0),
    actor_subject text NOT NULL CHECK (char_length(trim(actor_subject)) > 0),
    action text NOT NULL CHECK (char_length(trim(action)) > 0),
    entity_type text NOT NULL CHECK (entity_type IN ('resource', 'resource_closure', 'reservation')),
    entity_id uuid NOT NULL,
    request_id text,
    details jsonb NOT NULL DEFAULT '{}'::jsonb
);

CREATE INDEX audit_log_entity_idx
    ON bookingms.audit_log (entity_type, entity_id, occurred_at DESC);

CREATE INDEX audit_log_actor_idx
    ON bookingms.audit_log (actor_issuer, actor_subject, occurred_at DESC);

CREATE INDEX audit_log_occurred_at_idx
    ON bookingms.audit_log (occurred_at DESC);

-- +goose Down
DROP TABLE bookingms.audit_log;
