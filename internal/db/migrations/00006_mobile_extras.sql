-- +goose Up
-- Phase 6: sites (geofence), schedules and reminders, session-linked devices.

-- Places where check-ins are expected, e.g. depots. A site is never deleted,
-- only switched off, because check-ins refer to it.
CREATE TABLE sites (
    id         uuid PRIMARY KEY,
    name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    lat        double precision NOT NULL CHECK (lat BETWEEN -90 AND 90),
    lng        double precision NOT NULL CHECK (lng BETWEEN -180 AND 180),
    radius_m   double precision NOT NULL CHECK (radius_m BETWEEN 10 AND 50000),
    is_active  boolean NOT NULL DEFAULT true,
    created_by uuid REFERENCES users(id),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TRIGGER sites_updated_at BEFORE UPDATE ON sites
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- A template with geofence = true expects its check-ins to be made at a site.
ALTER TABLE checklist_templates ADD COLUMN geofence boolean NOT NULL DEFAULT false;

-- Worked out when a check-in is saved, from the sites active at that time:
--   site_id          the nearest active site whose radius contains the location
--   site_distance_m  metres to the nearest active site (NULL when there are none)
--   geofence_status  not_required | inside | outside (only for geofence templates)
-- Outside check-ins are flagged, never rejected.
ALTER TABLE checkins
    ADD COLUMN site_id uuid REFERENCES sites(id),
    ADD COLUMN site_distance_m double precision,
    ADD COLUMN geofence_status text NOT NULL DEFAULT 'not_required'
        CHECK (geofence_status IN ('not_required', 'inside', 'outside'));
-- Reports and reminders look up a template's check-ins by device time.
CREATE INDEX checkins_template_created_idx ON checkins(template_id, client_created_at);

-- When a template is due, for every active user of its role, on the given days
-- of the week, in each user's own time zone. A check-in made between opens_at
-- and due_at + grace_minutes completes that day's occurrence.
CREATE TABLE schedules (
    id                     uuid PRIMARY KEY,
    template_id            uuid NOT NULL REFERENCES checklist_templates(id),
    days_of_week           smallint[] NOT NULL
        CHECK (cardinality(days_of_week) BETWEEN 1 AND 7 AND days_of_week <@ '{1,2,3,4,5,6,7}'::smallint[]),
    opens_at               time NOT NULL,
    due_at                 time NOT NULL CHECK (due_at > opens_at),
    remind_before_minutes  integer NOT NULL CHECK (remind_before_minutes BETWEEN 0 AND 1440),
    grace_minutes          integer NOT NULL CHECK (grace_minutes BETWEEN 0 AND 1440),
    notify_missed          boolean NOT NULL DEFAULT true,
    is_active              boolean NOT NULL DEFAULT true,
    created_by             uuid REFERENCES users(id),
    created_at             timestamptz NOT NULL DEFAULT now(),
    updated_at             timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX schedules_template_id_idx ON schedules(template_id);
CREATE TRIGGER schedules_updated_at BEFORE UPDATE ON schedules
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Reminders already sent, so each is sent once per user and day.
CREATE TABLE schedule_notices (
    schedule_id uuid NOT NULL REFERENCES schedules(id) ON DELETE CASCADE,
    user_id     uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    local_date  date NOT NULL,
    kind        text NOT NULL CHECK (kind IN ('reminder', 'missed')),
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (schedule_id, user_id, local_date, kind)
);
CREATE INDEX schedule_notices_created_at_idx ON schedule_notices(created_at);

-- The session (refresh token family) a device registered from, so ending a
-- session also stops its pushes. NULL for devices registered before Phase 6.
ALTER TABLE devices ADD COLUMN session_id uuid;
CREATE INDEX devices_session_id_idx ON devices(session_id);

-- The audit log is browsed newest first, by actor or by action.
CREATE INDEX audit_logs_actor_idx ON audit_logs(actor_id, id);
CREATE INDEX audit_logs_action_idx ON audit_logs(action, id);

-- +goose Down
DROP INDEX IF EXISTS audit_logs_action_idx;
DROP INDEX IF EXISTS audit_logs_actor_idx;
ALTER TABLE devices DROP COLUMN IF EXISTS session_id;
DROP TABLE IF EXISTS schedule_notices;
DROP TABLE IF EXISTS schedules;
DROP INDEX IF EXISTS checkins_template_created_idx;
ALTER TABLE checkins
    DROP COLUMN IF EXISTS geofence_status,
    DROP COLUMN IF EXISTS site_distance_m,
    DROP COLUMN IF EXISTS site_id;
ALTER TABLE checklist_templates DROP COLUMN IF EXISTS geofence;
DROP TABLE IF EXISTS sites;
