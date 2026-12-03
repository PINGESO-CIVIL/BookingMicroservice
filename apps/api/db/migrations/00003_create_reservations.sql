-- +goose Up
CREATE TABLE bookingms.reservations (
    id uuid PRIMARY KEY,
    resource_id uuid NOT NULL REFERENCES bookingms.resources(id),
    responsible_issuer text NOT NULL CHECK (char_length(trim(responsible_issuer)) > 0),
    responsible_subject text NOT NULL CHECK (char_length(trim(responsible_subject)) > 0),
    start_at timestamptz NOT NULL,
    end_at timestamptz NOT NULL,
    status text NOT NULL CHECK (status IN ('confirmed', 'cancelled')),
    attributes jsonb NOT NULL DEFAULT '{}'::jsonb,
    cancellation_notice_seconds bigint NOT NULL CHECK (cancellation_notice_seconds >= 0),
    version bigint NOT NULL DEFAULT 1 CHECK (version >= 1),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (start_at < end_at),
    CONSTRAINT reservations_no_overlap EXCLUDE USING gist (
        resource_id WITH =,
        tstzrange(start_at, end_at, '[)') WITH &&
    ) WHERE (status = 'confirmed')
);

CREATE INDEX reservations_owner_start_idx
    ON bookingms.reservations (responsible_issuer, responsible_subject, start_at, id);

CREATE INDEX reservations_start_id_idx
    ON bookingms.reservations (start_at, id);

CREATE INDEX reservations_resource_confirmed_range_idx
    ON bookingms.reservations (resource_id, start_at, end_at)
    WHERE status = 'confirmed';

CREATE TABLE bookingms.idempotency_keys (
    responsible_issuer text NOT NULL,
    responsible_subject text NOT NULL,
    idempotency_key text NOT NULL CHECK (char_length(trim(idempotency_key)) > 0 AND char_length(idempotency_key) <= 128),
    request_hash text NOT NULL,
    reservation_id uuid NOT NULL REFERENCES bookingms.reservations(id),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (responsible_issuer, responsible_subject, idempotency_key)
);

-- +goose Down
DROP TABLE bookingms.idempotency_keys;
DROP TABLE bookingms.reservations;
