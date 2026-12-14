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
| 🔜 | GET | `/me/templates` | Active checklist templates for my role |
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
| 🔜 | CRUD | `/admin/templates`, `/admin/templates/{id}/items` | Every change increments the template version |
| 🔜 | GET | `/admin/checkins?user_id=&role=&template_id=&from=&to=` | Filters; `format=csv` exports |
| 🔜 | GET | `/admin/checkins/{id}/revisions` | Edit history |
| 🔜 | POST | `/admin/notifications` | Broadcast to a role or a list of users |
| 🔜 | GET | `/admin/audit-logs` | |

## Check-ins (authenticated) 🔜

| Method | Path | Notes |
|---|---|---|
| PUT | `/checkins/{id}` | Create or edit (client UUID). See OFFLINE_SYNC.md |
| POST | `/checkins/sync` | Batch of up to 50 |
| GET | `/checkins?updated_since=&cursor=&limit=` | My check-ins, delta sync |
| GET | `/checkins/{id}` | With answers and photos |
| GET | `/checkins/{id}/revisions` | My edit history |
| POST | `/checkins/{id}/attachments` | multipart: `id`, `item_id`, `taken_at`, `lat`?, `lng`?, `sha256`, `file`. Write-once |
| GET | `/attachments/{id}` | Streams the image (local disk) or redirects to a presigned URL (S3) |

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

## Notifications (authenticated) 🔜

| Method | Path | Notes |
|---|---|---|
| POST | `/devices` | `{ platform, fcm_token, app_version, locale }` (upsert) |
| DELETE | `/devices/{fcm_token}` | On logout |
| GET | `/notifications?cursor=` | In-app inbox |
| POST | `/notifications/{id}/read` · `/notifications/read-all` | |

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
| planned: `CHECKIN_TIME_IN_FUTURE`, `LOCATION_REQUIRED`, `ATTACHMENT_IMMUTABLE`, `ATTACHMENT_TOO_LARGE`, `UNSUPPORTED_MEDIA_TYPE`, `APP_UPDATE_REQUIRED` | | |
