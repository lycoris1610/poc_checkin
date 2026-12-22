-- +goose Up
-- Phase 5: devices for push, and the in-app notification inbox.
-- River's own job tables are created by `api migrate up` (rivermigrate), not here.

-- One row per FCM registration token. A token belongs to the user who last
-- registered it: when a phone changes hands, the token moves.
CREATE TABLE devices (
    id           uuid PRIMARY KEY,
    user_id      uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    platform     text NOT NULL CHECK (platform IN ('android', 'ios', 'web')),
    fcm_token    text NOT NULL UNIQUE CHECK (length(fcm_token) BETWEEN 1 AND 4096),
    app_version  text NOT NULL DEFAULT '',
    locale       text NOT NULL DEFAULT '',
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX devices_user_id_idx ON devices(user_id);
CREATE INDEX devices_last_seen_at_idx ON devices(last_seen_at);

-- The inbox. Push is best effort; this table is the record of what was sent.
CREATE TABLE notifications (
    id         uuid PRIMARY KEY,
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    type       text NOT NULL CHECK (type ~ '^[a-z][a-z0-9_]{1,49}$'),
    title      text NOT NULL,
    body       text NOT NULL DEFAULT '',
    data       jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_by uuid REFERENCES users(id),
    read_at    timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
-- Inbox pages, newest first, and the unread count.
CREATE INDEX notifications_user_created_idx ON notifications(user_id, created_at DESC, id DESC);
CREATE INDEX notifications_user_unread_idx ON notifications(user_id) WHERE read_at IS NULL;

-- +goose Down
DROP TABLE IF EXISTS notifications;
DROP TABLE IF EXISTS devices;
