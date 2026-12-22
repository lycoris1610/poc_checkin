# Flutter client guide

Notes for the mobile team on integrating with this API.

## Packages

| Need | Package |
|---|---|
| Google sign-in | `google_sign_in` |
| HTTP + token refresh | `dio` with an interceptor |
| Secure token storage | `flutter_secure_storage` |
| Offline DB / outbox | `drift` (SQLite) |
| Connectivity | `connectivity_plus` |
| Background sync | `workmanager` |
| GPS | `geolocator` (provides `isMocked` on Android) |
| Camera / picker | `image_picker` or `camera` |
| Compression | `flutter_image_compress` (≈1600 px long side, JPEG quality 80) |
| Push | `firebase_messaging` (+ `flutter_local_notifications` for foreground) |
| IDs | `uuid` (v7) |
| App version | `package_info_plus` |

Check each package's current major version. `google_sign_in` in particular changed
its API in recent major versions.

## Google sign-in

1. In Google Cloud Console, create OAuth clients for **Web**, **Android** (package
   name + SHA-1 for debug and release keys), and **iOS** (bundle ID).
2. In Flutter, pass the **Web client ID as `serverClientId`**. The ID token then has
   that Web client ID as its audience.
3. Put the Web client ID in `GOOGLE_CLIENT_IDS`. Add the Android and iOS client IDs
   too, so tokens whose audience is a platform client are accepted.
4. Send the token:

```http
POST /api/v1/auth/google
{ "id_token": "<google id token>", "device_id": "<stable install id>" }
```

Response:

```json
{ "data": {
  "token_type": "Bearer",
  "access_token": "…", "access_token_expires_at": "…",
  "refresh_token": "…", "refresh_token_expires_at": "…",
  "user": { "id": "…", "email": "…", "role": { "code": "driver", … }, … }
}}
```

Errors to handle: `NOT_PROVISIONED` (ask an admin to add you), `ACCOUNT_DISABLED`,
`ACCOUNT_MISMATCH`, `INVALID_GOOGLE_TOKEN`.

## Token refresh (important)

* On `401 TOKEN_EXPIRED`, call `POST /auth/refresh` and retry the request.
* **Run only one refresh at a time.** Queue other requests while a refresh is in
  flight. Refresh tokens are single-use, so two parallel refreshes look like token
  theft and the server logs the user out (`REFRESH_TOKEN_REUSED`).
* Background sync (workmanager) runs in a separate isolate and must use the same
  lock. For example, keep a lock row in the drift database and save the new tokens
  before releasing it.
* On `REFRESH_TOKEN_REUSED`, `REFRESH_TOKEN_EXPIRED`, `INVALID_TOKEN`,
  `SESSION_REVOKED`, or `ACCOUNT_DISABLED`, clear the tokens and show the login screen. Keep unsynced
  outbox data so it can be sent after the user signs in again.

## Headers to send

| Header | Purpose |
|---|---|
| `Authorization: Bearer <access_token>` | Auth |
| `X-Request-ID: <uuid>` | Echoed back and logged, so a bug report can name it |
| `X-App-Version: 1.4.2+57` | Force update: older than `APP_MIN_VERSION` gets `426 APP_UPDATE_REQUIRED`. Also stored on check-ins |
| `X-Device-ID: <install id>` | Stored on check-ins. Also send it as `device_id` at login: it names the session in `/me/sessions` |

## App start and force update

On every start, before login, call `GET /api/v1/app/config`:

* If the app's version is older than `min_supported_version`, show a blocking update
  screen with the store link from `update_urls`. Any API call can also answer
  `426 APP_UPDATE_REQUIRED` (with the same details) if the minimum is raised while the
  app is open: show the same screen.
* If it is older than `latest_version`, offer the update but let the user continue.
* Compare `server_time` with the device clock and warn when they differ by more than a
  few minutes: check-ins use the device time.
* `limits.max_upload_bytes` and `limits.sync_batch_max` size photo compression and
  sync batches. `features.push: false` means pushes are only logged, so rely on the
  inbox.

## Rate limits

`/auth/*` (per IP) and photo uploads (per user) answer `429 RATE_LIMITED` when called
too often. Wait the `Retry-After` seconds before trying again; for uploads, keep the
photo in the outbox and let the sync retry.

## Today's tasks and sessions

* `GET /me/schedule` lists what is due today in the user's time zone, with a status
  (`upcoming`, `open`, `overdue`, `done`, `late`, `missed`). Use it for the home screen
  and refresh it after a sync. The server works out the status from synced check-ins,
  so a check-in still in the outbox shows as not done until it is sent.
* A `checkin_reminder` or `checkin_missed` push has `data.template_id`: open that
  checklist on tap.
* For a template with `geofence: true`, compare the fix with `GET /me/sites` and warn
  the user when they aren't at a site, but let them save: the server flags it as
  `geofence_status: outside` and doesn't reject it.
* A "Signed-in devices" screen can use `GET /me/sessions` and
  `DELETE /me/sessions/{id}`. Ending a session also removes that phone's push
  registration.

## Location

Request "while in use" permission. Before saving a check-in, get a fresh fix with
high accuracy, and send `accuracy_m`, `location_at` (the fix time), and
`is_mocked_location`. If no fix is available, the app should not save the check-in
(GPS is required).

## Push notifications

After login, on every app start, and whenever FCM rotates the token
(`onTokenRefresh`), call `POST /api/v1/devices`
`{ "platform": "android", "fcm_token": "…", "app_version": "1.2.0", "locale": "th-TH" }`.
On logout, call `DELETE /api/v1/devices/{fcm_token}` (URL-encoded) **before** discarding
the session tokens.

Every push has `data.notification_id` and `data.type`, plus any deep-link fields the
sender added, e.g. `{ "type": "checkin_reminder", "template_id": "…" }`. All values are
strings. On tap, open the target and call `POST /notifications/{id}/read`.

The inbox (`GET /notifications`) is the source of truth: pushes can be delayed or
dropped by the OS. Show `meta.unread_count` as the badge and refresh the inbox on
app start and when a push arrives in the foreground.
