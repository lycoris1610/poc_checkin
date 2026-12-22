# Offline sync contract

The Flutter app must work with no network. Everything the user does is written to
a local SQLite outbox first and sent to the API later. The API is designed so that
**sending the same thing twice is always safe**.

## Rules

1. **Client-generated IDs.** The app creates the check-in `id` and each photo `id`
   (UUID v7) at creation time, offline. The server never invents these IDs.
2. **Upsert by ID.** `PUT /checkins/{id}` creates or updates. Sending a check-in whose
   content matches what the server has (a retry) returns `200` with
   `"result": "unchanged"`, whatever `base_revision` says.
3. **Device timestamps are data.** The app sends `client_created_at` (set once) and
   `client_updated_at` (set on every local edit), RFC 3339 with offset, e.g.
   `2026-12-14T08:15:30.123+07:00`. The server also records `server_received_at`.
4. **Future times are rejected** (more than 5 minutes ahead of the server clock):
   `422 CHECKIN_TIME_IN_FUTURE`. The app should then tell the user to fix the
   device clock.
5. **GPS is required**: `lat`, `lng`, `accuracy_m`, `location_at`, `is_mocked_location`.
   Missing location → `422 LOCATION_REQUIRED`.
6. **Photos are immutable.** Upload with a client photo `id`. Same `id` and same
   SHA-256 → `200` (already stored). Same `id` with different content →
   `409 ATTACHMENT_IMMUTABLE`. There is no endpoint to replace or delete a photo, and
   the database refuses updates and deletes too. A `422` on `sha256` means the bytes
   arrived damaged: send the same photo again.

## Sync order (per check-in)

```
1. PUT  /api/v1/checkins/{id}                 (JSON: answers, GPS, timestamps)
2. POST /api/v1/checkins/{id}/attachments     (one request per photo, multipart)
```

The check-in must exist before its photos (`404` otherwise). Until every photo item
has the photos it needs (`min_count`, or 1 for a required item), the server reports
`"media_complete": false`; admins see it as "waiting for photos" rather than
incomplete. Each upload updates the check-in's `updated_at`, so delta sync on other
devices sees the new photo.

Batch alternative for step 1: `POST /api/v1/checkins/sync` with up to 50 check-ins,
returning one result per item:

```json
{ "results": [
  { "id": "0193…", "result": "created",   "revision": 1 },
  { "id": "0193…", "result": "updated",   "revision": 3 },
  { "id": "0193…", "result": "unchanged", "revision": 2 },
  { "id": "0193…", "result": "conflict",  "revision": 4, "server": { … } },
  { "id": "0193…", "result": "rejected",  "error": { "code": "LOCATION_REQUIRED", … } }
]}
```

## Editing and conflicts

Check-ins are editable and keep full history.

* The app sends `base_revision` (the server revision it last saw; `0` for new).
* If `base_revision` equals the server's `revision`, the edit is applied, the old
  version is copied to `checkin_revisions`, and `revision` increments.
* If they differ (the same user edited on two devices), the edit with the later
  `client_updated_at` wins; the losing version is still saved in
  `checkin_revisions`, so nothing is lost. If the incoming edit is older, the
  server returns `409 CHECKIN_CONFLICT` (in a batch: `"result": "conflict"`) with its
  current copy in `server`, and the app replaces its local copy.
* `GET /checkins/{id}/revisions` lists earlier versions: `reason` is `edited` (replaced
  by an accepted edit) or `conflict_lost` (an edit that lost and was not applied).
* `client_created_at` and `template_id` can't change on an edit.

Editing answers never touches photos. New photos may be added during an edit;
existing photos stay as they are.

## Reading back (delta sync)

`GET /api/v1/checkins?updated_since=<server timestamp>&cursor=…` returns check-ins
changed since the last sync (for example, edits from another device), oldest change
first. Follow `meta.next_cursor`, keeping the same `updated_since`, until it is `null`.
Then store `meta.server_time` and use it as the next `updated_since`; don't use the
device clock for this. `server_time` is set 10 seconds before the request, so a write
that was still committing isn't missed; the app may receive a check-in it already has,
and should upsert by `id`.

## Client checklist (Flutter)

* Outbox table with `status` (`pending`, `syncing`, `done`, `failed`), `attempts`,
  `next_attempt_at`; exponential backoff with jitter.
* Sync triggers: app start, connectivity regained, after each local save, and a
  periodic background task.
* Stop retrying (and show the user) on `4xx` other than `408`/`429`; retry on network
  errors, `408`, `429`, and `5xx`.
* Keep photo files in the app documents directory until the server confirms them.
