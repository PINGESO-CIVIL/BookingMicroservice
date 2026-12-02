-- +goose Up
CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE bookingms.resources (
    id uuid PRIMARY KEY,
    name text NOT NULL CHECK (char_length(trim(name)) > 0 AND char_length(name) <= 128),
    enabled boolean NOT NULL DEFAULT true,
    time_zone text NOT NULL CHECK (char_length(trim(time_zone)) > 0 AND char_length(time_zone) <= 64),
    cancellation_notice_seconds bigint NOT NULL CHECK (cancellation_notice_seconds >= 0),
    min_duration_seconds bigint NOT NULL CHECK (min_duration_seconds >= 60),
    max_duration_seconds bigint NOT NULL CHECK (max_duration_seconds >= min_duration_seconds),
    slot_duration_seconds bigint NOT NULL CHECK (
        slot_duration_seconds >= 60
        AND slot_duration_seconds % 60 = 0
        AND slot_duration_seconds >= min_duration_seconds
        AND slot_duration_seconds <= max_duration_seconds
    ),
    external_ref_system text CHECK (external_ref_system IS NULL OR (char_length(trim(external_ref_system)) > 0 AND char_length(external_ref_system) <= 128)),
    external_ref_id text CHECK (external_ref_id IS NULL OR (char_length(trim(external_ref_id)) > 0 AND char_length(external_ref_id) <= 128)),
    attributes jsonb NOT NULL DEFAULT '{}'::jsonb,
    version bigint NOT NULL DEFAULT 1 CHECK (version >= 1),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((external_ref_system IS NULL) = (external_ref_id IS NULL))
);

CREATE INDEX resources_enabled_id_idx ON bookingms.resources (enabled, id);

CREATE TABLE bookingms.resource_schedule_rules (
    id uuid PRIMARY KEY,
    resource_id uuid NOT NULL REFERENCES bookingms.resources(id) ON DELETE CASCADE,
    day_of_week smallint NOT NULL CHECK (day_of_week BETWEEN 1 AND 7),
    start_local_time text NOT NULL CHECK (start_local_time ~ '^(?:[01][0-9]|2[0-3]):[0-5][0-9]$'),
    end_local_time text NOT NULL CHECK (end_local_time ~ '^(?:[01][0-9]|2[0-3]):[0-5][0-9]$'),
    CHECK (start_local_time < end_local_time)
);

CREATE INDEX resource_schedule_rules_resource_day_idx
    ON bookingms.resource_schedule_rules (resource_id, day_of_week, start_local_time);

CREATE TABLE bookingms.resource_closures (
    id uuid PRIMARY KEY,
    resource_id uuid NOT NULL REFERENCES bookingms.resources(id) ON DELETE CASCADE,
    start_at timestamptz NOT NULL,
    end_at timestamptz NOT NULL,
    reason text NOT NULL CHECK (char_length(trim(reason)) > 0 AND char_length(reason) <= 500),
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK (start_at < end_at)
);

CREATE INDEX resource_closures_resource_range_idx
    ON bookingms.resource_closures (resource_id, start_at, end_at);

-- +goose Down
DROP TABLE bookingms.resource_closures;
DROP TABLE bookingms.resource_schedule_rules;
DROP TABLE bookingms.resources;
