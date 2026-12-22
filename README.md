# Check-in API

Go (Gin) + PostgreSQL backend for a Flutter field-work app: Google sign-in,
admin-managed users with one role each, per-role checklist templates, offline-first
check-ins with GPS and photos, and push notifications.

**Status:** Phases 0–6 are done (foundation, Google login, sessions, users and roles,
checklist templates, check-ins with offline sync, photos, notifications, and the mobile
extras: force update, schedules and reminders, geofence, reports and CSV, session
management, rate limiting).
See [docs/ROADMAP.md](docs/ROADMAP.md) for what comes next.

## Quick start (Docker)

```bash
cp .env.example .env            # set SYSTEM_ADMIN_EMAILS to your Google email
docker compose up -d --build    # postgres → migrate → api
curl localhost:8080/readyz      # {"status":"ready"}
```

Sign in without Google (dev only, `DEV_LOGIN_ENABLED=true`):

```bash
TOKEN=$(curl -s -XPOST localhost:8080/api/v1/auth/dev-login \
  -d '{"email":"admin@example.com"}' | jq -r .data.access_token)

curl -s localhost:8080/api/v1/me -H "Authorization: Bearer $TOKEN" | jq

# add a driver
curl -s -XPOST localhost:8080/api/v1/admin/users -H "Authorization: Bearer $TOKEN" \
  -d '{"email":"driver1@example.com","name":"Somchai","role":"driver","timezone":"Asia/Bangkok"}' | jq
```

### Photos in a local S3 bucket (SeaweedFS)

To run the API on the S3 driver, as with Cloudflare R2 or AWS S3 in production:

```bash
make up-s3        # adds SeaweedFS, creates the checkin-photos bucket, STORAGE_DRIVER=s3
make s3-import    # once: copies photos already in the uploads volume into the bucket
```

S3 API: http://localhost:8333 (dev keys `checkin-dev` / `checkin-dev-secret`). Bucket
browser: http://localhost:8888/buckets/checkin-photos/. To make it the default for
`make up`, add `STORAGE_DRIVER=s3` and `COMPOSE_PROFILES=s3` to `.env`. Plain `make up`
goes back to disk; photos uploaded meanwhile stay only in the bucket.
Downloads stream through the API: signed links would name `seaweedfs:8333`, which
only resolves inside Docker.

Optional DB browser: `docker compose --profile tools up -d pgadmin`, then open
http://localhost:5050 (admin@example.com / admin). Connect to host `postgres`,
user/password `checkin`.

## Local development (without Docker for the API)

Requires Go 1.26+ (`go.mod` pins the toolchain CI uses) and Docker for the integration tests.

```bash
docker compose up -d postgres
cp .env.example .env
make tidy          # first time: resolves deps and writes go.sum (commit it)
make migrate-up
make run
make test              # unit tests
make test-integration  # Postgres + S3 in Docker, via testcontainers
make ci                # what CI runs: gofmt, vet, race tests, integration tests
```

`make help` lists all targets.

## Configuration

All configuration is through environment variables. See [.env.example](.env.example).

| Variable | Default | Notes |
|---|---|---|
| `APP_ENV` | `development` | `production` enables Gin release mode, forbids dev login, and requires Google client IDs |
| `DATABASE_URL` | required | |
| `MIGRATE_ON_START` | `false` | Alternative to the `migrate` command |
| `JWT_SECRET` | required | ≥ 32 characters |
| `ACCESS_TOKEN_TTL` / `REFRESH_TOKEN_TTL` | `15m` / `720h` | |
| `GOOGLE_CLIENT_IDS` | | Comma-separated Web / Android / iOS client IDs |
| `GOOGLE_HOSTED_DOMAINS` | | Restrict sign-in to Workspace domains |
| `SYSTEM_ADMIN_EMAILS` | required | Upserted as active `system_admin` at every start |
| `DEV_LOGIN_ENABLED` | `false` | Local testing only |
| `TRUSTED_PROXIES` | none | CIDRs of your load balancer (for client IP) |
| `LOG_LEVEL` / `LOG_FORMAT` | `info` / `json` | |
| `CHECKIN_MAX_FUTURE` | `5m` | Device times further ahead are rejected |
| `CHECKIN_LATE_AFTER` | `168h` | Check-ins received later than this are flagged `received_late` |
| `STORAGE_DRIVER` | `local` | `local` (disk) or `s3` (any S3-compatible bucket) |
| `STORAGE_LOCAL_DIR` | `./data/uploads` | Docker compose sets `/app/data/uploads` (the `uploads` volume) |
| `S3_ENDPOINT` / `S3_BUCKET` | | With `s3`: host[:port] and an existing bucket, both required |
| `S3_ACCESS_KEY_ID` / `S3_SECRET_ACCESS_KEY` | | With `s3`: required |
| `S3_REGION` / `S3_USE_SSL` / `S3_PATH_STYLE` | `us-east-1` / `true` / `false` | `auto` for R2; path style for MinIO |
| `S3_PREFIX` | | Folder inside the bucket |
| `S3_PRESIGNED_DOWNLOADS` | `false` | Downloads redirect to a short-lived signed URL instead of streaming through the API |
| `MAX_UPLOAD_BYTES` | `10485760` | Largest photo accepted |
| `FCM_CREDENTIALS_FILE` | | Firebase service account key. Empty: pushes are logged, not sent |
| `DEVICE_STALE_AFTER` | `6480h` | Devices not registered for this long are removed |
| `APP_MIN_VERSION` / `APP_LATEST_VERSION` | | Force update: older `X-App-Version` gets `426 APP_UPDATE_REQUIRED`. Empty: no minimum |
| `APP_UPDATE_URL_ANDROID` / `APP_UPDATE_URL_IOS` | | Store links returned with the versions |
| `RATE_LIMIT_AUTH_PER_MINUTE` | `20` | `/auth/*` per client IP; `0` turns it off |
| `RATE_LIMIT_UPLOADS_PER_MINUTE` | `120` | Photo uploads per user; `0` turns it off |

## Commands

```
api serve                 start the HTTP server (default)
api migrate up|down|status|redo|version
```

## How roles work

* Each user has **exactly one role**. Seeded roles: `system_admin`, `accounting`,
  `engineering`, `driver`, `officer`. Admins can add more.
* `system_admin` comes only from `SYSTEM_ADMIN_EMAILS`. The API won't assign it, and
  won't change a system admin's role or status. To remove an admin, take the email
  out of the variable and change the role directly in the database.
* Only users an admin has added can sign in.

## Documentation

* [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): decisions, full data model, storage
* [docs/API.md](docs/API.md): endpoints (implemented and planned), error codes
* [docs/OFFLINE_SYNC.md](docs/OFFLINE_SYNC.md): offline, idempotency, timestamps, edit conflicts
* [docs/MOBILE_FLUTTER.md](docs/MOBILE_FLUTTER.md): Flutter integration (sign-in, token refresh, GPS, push)
* [docs/ROADMAP.md](docs/ROADMAP.md): phases and suggested features
* [docs/DEPLOY.md](docs/DEPLOY.md): production on a VPS behind Cloudflare Tunnel, backups

## Project layout

```
cmd/api/              main (serve | migrate)
internal/config/      env config + validation
internal/db/          pgx pool, embedded migrations (internal/db/migrations)
internal/apperr/      error type + JSON shape
internal/audit/       audit log
internal/auth/        Google verify, JWT, refresh tokens, middleware, handlers
internal/user/        users & roles
internal/checklist/   checklist templates & items (versioned)
internal/checkin/     check-ins: upsert, batch sync, revisions, delta sync, photos
internal/storage/     file storage: local disk and S3 drivers
internal/notify/      devices, inbox, FCM push via River jobs
internal/site/        sites and the geofence check
internal/schedule/    schedules, reminder job, completion and missed reports
internal/app/         GET /app/config and the force-update check
internal/csvout/      CSV downloads
internal/httpserver/  router + middleware
internal/server/      wires everything into one handler + job client (used by main and the integration tests)
```
