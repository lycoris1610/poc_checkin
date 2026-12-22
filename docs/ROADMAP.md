# Roadmap

| Phase | Scope | Status | Done when |
|---|---|---|---|
| 0. Foundation | Layout, config, slog, Docker/compose, goose migrations, health checks, docs | ✅ | `docker compose up` → `/readyz` is ready |
| 1. Auth & users | Google ID-token login, JWT + rotating refresh tokens, admin bootstrap from env, RBAC, admin users/roles API, audit log, dev login | ✅ | Admin adds a user with a role; that user signs in |
| 2. Checklists | `checklist_templates` and `checklist_items` (versioned, item types incl. photo), admin CRUD, `GET /me/templates` | ✅ | Each role sees its own templates; edits increment the version |
| 3. Check-ins | `PUT /checkins/{id}` upsert, batch sync, revisions, timestamp + GPS validation, answer snapshots, delta sync | ✅ | Replaying a batch changes nothing; edits appear in history |
| 4. Photos | Storage interface, local disk driver, write-once upload, `media_complete`, authenticated download, DB trigger blocking update/delete | ✅ | Photos attach offline-first and can't be replaced |
| 5. Notifications | `devices`, `notifications` inbox, River queue, FCM sender, dead-token cleanup | ✅ | Test push reaches a phone; inbox shows it |
| 6. Mobile extras | `/app/config` force update, schedules + reminders, geofence by site, reports + CSV, session management, rate limiting, admin check-in search, audit log | ✅ | Old app versions get 426; reminders arrive once in the user's time zone; reports export to CSV |
| 7. Hardening | OpenAPI (swag, Swagger UI at `/swagger/index.html`), integration tests (testcontainers: Postgres, S3), GitHub Actions CI, S3-compatible storage driver, database + photo backups | ✅ | CI runs every API flow against real Postgres; photos can live in a bucket; backups cover photos |

## Next steps

All phases are done. Left before and around go-live:

- [ ] **Real push test**: add a Firebase service account key (`FCM_CREDENTIALS_FILE`, see
  [DEPLOY.md](DEPLOY.md#push-notifications-optional)) and check a push reaches a real phone and its inbox.
  Never commit the key.
- [ ] **Nightly backups on the VPS**: install rclone, configure an off-site remote, and schedule
  `scripts/backup.sh` with `BACKUP_REMOTE` set ([DEPLOY.md](DEPLOY.md#6-backups)). Run it once
  by hand and test a restore.
- [ ] **Unit tests for `user` and `httpserver`**: `user` has none of its own (only the
  integration tests cover it); `httpserver` has some, but its middleware gaps need filling.
- [ ] **Real Go module path**: replace the placeholder `github.com/yourorg/checkin-api` in
  `go.mod` and every import, then regenerate Swagger and Postman.

## Further features worth adding for the mobile app

Done in Phase 6: force update, schedules and reminders, geofence, session management,
rate limiting, reports and CSV.

* **Account deletion request**, if the app is ever published publicly.
* **Localised notifications**: reminder texts are English only; use `devices.locale`.
* **Supervisor alerts**: send missed check-ins to a supervisor role, not only the user.
* **Role history**: reports use each user's role now; record role changes to report the past exactly.
* **Shared rate limits**: limits are kept in memory per API instance; move them to Postgres or Redis before running more than one.
