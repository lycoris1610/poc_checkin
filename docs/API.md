# API reference

Base path: `/api/v1`. JSON in and out. Successful responses wrap data in
`{"data": …}` (lists add `"meta"`). Errors always look like this:

```json
{ "error": { "code": "VALIDATION_FAILED", "message": "Some fields are invalid.",
             "details": { "email": "must be a valid email address" } } }
```

Interactive docs: Swagger UI at `/swagger/index.html` (spec at `/swagger/doc.json`).
Served only when the binary is built with `-tags swagger` (`make run`, `make build-dev`,
docker compose) **and** `APP_ENV=development`. Production builds (`make build`, a plain
`docker build`) leave Swagger out of the binary entirely. The spec is generated from
handler annotations into `docs/swagger/`: run `make swagger` after changing a handler
and commit the result.

Postman: import `docs/postman/checkin-api.postman_collection.json`. Set the `devEmail`
collection variable to a provisioned email and run **auth / Dev login** first: it stores
the tokens, and every other request uses them. Regenerate with `make postman` after
`make swagger`.

Status legend: ✅ implemented · 🔜 planned (see ROADMAP.md)

## System

| | Method | Path | Notes |
|---|---|---|---|
| ✅ | GET | `/healthz` | Process is up |
| ✅ | GET | `/readyz` | DB reachable |
| 🔜 | GET | `/api/v1/app/config` | `min_supported_version`, `latest_version`, feature flags, `server_time` |

## Auth (public)

| | Method | Path | Body |
|---|---|---|---|
| ✅ | POST | `/auth/google` | `{ "id_token", "device_id"? }` → token pair |
| ✅ | POST | `/auth/refresh` | `{ "refresh_token", "device_id"? }` → new token pair (old token is revoked) |
| ✅ | POST | `/auth/logout` | `{ "refresh_token" }` → `204`, revokes that session |
| ✅ | POST | `/auth/dev-login` | `{ "email" }`. Only when `DEV_LOGIN_ENABLED=true` (never in production) |

## Me (authenticated)

| | Method | Path | Notes |
|---|---|---|---|
| ✅ | GET | `/me` | Current user with role |
| ✅ | GET | `/me/templates` | Active checklist templates for my role, with current items in display order |
| 🔜 | GET | `/me/sessions` · DELETE `/me/sessions/{id}` | List and revoke my devices |

## Admin (role `system_admin`)

| | Method | Path | Notes |
|---|---|---|---|
| ✅ | GET | `/admin/users?q=&role=&status=&limit=&offset=` | Search users |
| ✅ | POST | `/admin/users` | `{ email, name, role, timezone? }`. `role` is a role **code**; `system_admin` is refused |
| ✅ | GET | `/admin/users/{id}` | |
| ✅ | PATCH | `/admin/users/{id}` | `{ name?, role?, status?, timezone? }`. Disabling or changing role revokes sessions. A system admin's role and status can't be changed here |
| ✅ | GET | `/admin/roles` | |
| ✅ | POST | `/admin/roles` | `{ code, name, description? }`. `code` matches `^[a-z][a-z0-9_]{1,49}$` |
| ✅ | PATCH | `/admin/roles/{id}` | `{ name?, description? }`. Codes can't be changed |
| ✅ | GET | `/admin/templates?role=&active=&include_archived=` | Templates with their items |
| ✅ | POST | `/admin/templates` | `{ role, name, description?, is_active?, items?[] }`. Starts at version 1 |
| ✅ | GET | `/admin/templates/{id}?include_archived=` | |
| ✅ | PATCH | `/admin/templates/{id}` | `{ role?, name?, description?, is_active? }`. Templates are never deleted: set `is_active: false` |
| ✅ | POST | `/admin/templates/{id}/items` | `{ label, item_type, options?, is_required?, sort_order? }` → the whole template |
| ✅ | PATCH | `/admin/templates/{id}/items/{item_id}` | `{ label?, options?, is_required?, sort_order? }`. `item_type` can't change → the whole template |
| ✅ | DELETE | `/admin/templates/{id}/items/{item_id}` | Archives the item (past check-ins keep it) → the whole template |
| 🔜 | GET | `/admin/checkins?user_id=&role=&template_id=&from=&to=` | Filters; `format=csv` exports |
| 🔜 | GET | `/admin/checkins/{id}/revisions` | Edit history |
| 🔜 | POST | `/admin/notifications` | Broadcast to a role or a list of users |
| 🔜 | GET | `/admin/audit-logs` | |

## Checklist templates

A template belongs to one role and has a `version`. Every change to the template or to
any of its items adds 1; a request that changes nothing leaves it as it is. Check-ins
(Phase 3) record the version they were filled against.

| `item_type` | `options` | Answer value (Phase 3) |
|---|---|---|
| `checkbox` | none | `true` / `false` |
| `text` | `max_length`? (1–10000) | string |
| `number` | `min`?, `max`? | number |
| `select` | `choices` (1–100, unique), `multiple`? | one choice, or a list when `multiple` |
| `photo` | `min_count`? (0–20), `max_count`? (1–20) | attachments (Phase 4) |

Keys that don't belong to the item's type, or that aren't listed, are refused with
`VALIDATION_FAILED`. In a PATCH, leaving `options` out keeps them, and `null` or `{}`
clears them. Items are listed by `sort_order`; a new item without one goes last.

## Check-ins (authenticated)

| | Method | Path | Notes |
|---|---|---|---|
| ✅ | PUT | `/checkins/{id}` | Create or edit (client UUID). `201` created; `200` with `"result": "updated"` or `"unchanged"`; `409 CHECKIN_CONFLICT`. See OFFLINE_SYNC.md |
| ✅ | POST | `/checkins/sync` | `{ "checkins": [ { "id", …PUT body } ] }`, up to 50 → `{ "results": [ … ] }` |
| ✅ | GET | `/checkins?updated_since=&cursor=&limit=` | My check-ins, delta sync. `meta.next_cursor`, `meta.server_time` |
| ✅ | GET | `/checkins/{id}` | With answers and photos |
| ✅ | GET | `/checkins/{id}/revisions` | My edit history, newest first |
| ✅ | POST | `/checkins/{id}/attachments` | multipart: `id`, `item_id`, `taken_at`, `lat`?, `lng`?, `sha256`, `file`. Write-once: `201` stored, `200` same photo again, `409 ATTACHMENT_IMMUTABLE` |
| ✅ | GET | `/attachments/{id}` | Streams the image to its owner or a system admin (others: `404`). `ETag` = SHA-256, `If-None-Match` → `304`. S3 (later): redirects to a short-lived link |

`PUT /checkins/{id}` body:

```json
{
  "template_id": "…", "template_version": 3, "base_revision": 0,
  "client_created_at": "2026-12-14T08:15:30+07:00",
  "client_updated_at": "2026-12-14T08:15:30+07:00",
  "location": { "lat": 13.7563, "lng": 100.5018, "accuracy_m": 8.5,
                "captured_at": "2026-12-14T08:15:20+07:00", "is_mocked": false },
  "note": "…",
  "answers": [ { "item_id": "…", "value": true }, { "item_id": "…", "value": "OK" } ]
}
```

Optional headers on `PUT` and `sync`: `X-Device-ID`, `X-App-Version`, and `X-Device-Time`
(the device clock when the request is sent, RFC 3339), from which the server stores
`clock_skew_seconds`.

Validation:

* `template_id` must be a template of the user's role (inactive templates are still
  accepted) and can't change on an edit. `template_version` must be between 1 and the
  template's current version.
* **Required items** are enforced only when `template_version` is the current one, so a
  check-in filled offline against an older version is still accepted. Answers to items
  archived since are accepted the same way.
* Values by item type: checkbox `true`/`false`, text a string, number a number within
  `min`/`max`, select one of `choices` (a list when `multiple`). `null` = unanswered.
  Photo items take no value (Phase 4 uploads).
* `location` must be complete, or `422 LOCATION_REQUIRED` lists the missing fields.
* A device time more than `CHECKIN_MAX_FUTURE` (5 min) ahead → `422 CHECKIN_TIME_IN_FUTURE`.
  A check-in first received more than `CHECKIN_LATE_AFTER` (7 days) after
  `client_created_at` is accepted with `received_late: true`.
* `media_complete` is `false` until every current photo item has the photos it needs
  (`min_count`, or 1 for a required item); each upload updates it.

Photos (`POST /checkins/{id}/attachments`):

* Send the check-in first (`404` otherwise). The item must be a photo item of the
  check-in's template; an item at `max_count` refuses more (`422`).
* JPEG, PNG, HEIC or WebP, detected from the file's bytes (`415 UNSUPPORTED_MEDIA_TYPE`
  otherwise), up to `MAX_UPLOAD_BYTES` (10 MiB, `413 ATTACHMENT_TOO_LARGE`).
* `sha256` must match the bytes received (`422`: the upload was damaged, send it again).
  `taken_at` follows the same future-time rule as check-ins.
* Check-ins list their photos in `attachments`, each with a `url` to download it with
  the bearer token. `width`/`height` are filled for JPEG and PNG.

## Notifications (authenticated)

| | Method | Path | Notes |
|---|---|---|---|
| ✅ | POST | `/devices` | `{ platform, fcm_token, app_version?, locale? }`. Upsert by token: `201` new, `200` updated. A token registered by another account moves to this one |
| ✅ | DELETE | `/devices/{fcm_token}` | On logout. Always `204` |
| ✅ | GET | `/notifications?cursor=&limit=&unread_only=` | In-app inbox, newest first. `meta.next_cursor`, `meta.unread_count` |
| ✅ | POST | `/notifications/{id}/read` · `/notifications/read-all` | `read` keeps the first `read_at`; `read-all` returns `{ "updated": n }` |
| ✅ | POST | `/admin/notifications` | `{ role \| user_ids, type?, title, body?, data? }` → `201 { recipients, pushes_queued }` |

How sending works:

* Each recipient (active users only) gets an inbox entry, and a push job is queued for
  each of their devices in the same transaction. River sends them through FCM and
  retries temporary failures with backoff, for about a day.
* Pushes carry `notification` (title, body) and `data` with `notification_id`, `type`
  and the request's `data` fields, all strings. Use them for deep links.
* A token FCM reports as unregistered is deleted. Devices that haven't registered for
  `DEVICE_STALE_AFTER` (270 days) are removed by a daily job.
* A device whose token has moved to another user never gets the earlier user's pushes.
* Without `FCM_CREDENTIALS_FILE`, pushes are logged instead of sent.

## Error codes

| Code | HTTP | Meaning |
|---|---|---|
| `BAD_REQUEST` | 400 | Malformed JSON / missing required body field |
| `VALIDATION_FAILED` | 422 | See `details` per field |
| `UNAUTHENTICATED` | 401 | No bearer token |
| `TOKEN_EXPIRED` | 401 | Refresh and retry |
| `INVALID_TOKEN` | 401 | Sign in again |
| `INVALID_GOOGLE_TOKEN` | 401 | Google token failed verification |
| `REFRESH_TOKEN_REUSED` / `REFRESH_TOKEN_EXPIRED` | 401 | Sign in again |
| `NOT_PROVISIONED` | 403 | Email not added by an admin |
| `ACCOUNT_DISABLED` | 403 | |
| `ACCOUNT_MISMATCH` | 403 | Email linked to another Google account |
| `FORBIDDEN` | 403 | Wrong role |
| `SYSTEM_ADMIN_MANAGED_BY_ENV` | 403 | Change `SYSTEM_ADMIN_EMAILS` instead |
| `NOT_FOUND` | 404 | |
| `CONFLICT` | 409 | Duplicate (e.g. email, role code) |
| `INTERNAL` | 500 | Logged with `request_id` |
| `LOCATION_REQUIRED` | 422 | `details.missing` lists the location fields not sent |
| `CHECKIN_TIME_IN_FUTURE` | 422 | Fix the device clock |
| `CHECKIN_CONFLICT` | 409 | Replace the local copy with `details.server` |
| `ATTACHMENT_IMMUTABLE` | 409 | Another photo already uses this id; photos can't be replaced |
| `ATTACHMENT_TOO_LARGE` | 413 | `details.max_bytes` |
| `UNSUPPORTED_MEDIA_TYPE` | 415 | Not JPEG, PNG, HEIC or WebP |
| planned: `APP_UPDATE_REQUIRED` | | |
