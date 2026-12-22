#!/usr/bin/env bash
# Back up the production database and photos into backups/, and optionally
# copy them off the server. Run from the repository root on the VPS, by hand
# or from cron (see "Backups" in docs/DEPLOY.md):
#   scripts/backup.sh
#
#   backups/checkin-<UTC time>.dump  pg_dump, custom format; older than KEEP_DAYS are deleted
#   backups/uploads/                 photos (STORAGE_DRIVER=local), mirrored incrementally:
#                                    photos never change, so only new files are copied
#
# Settings (environment):
#   KEEP_DAYS=14        days of database dumps to keep locally
#   BACKUP_DIR=backups
#   BACKUP_REMOTE=      rclone destination, e.g. r2:checkin-backups; empty = local only
#   COMPOSE_ARGS, ENV_FILE  for testing against another compose stack
set -euo pipefail

cd "$(dirname "$0")/.."
BACKUP_DIR="${BACKUP_DIR:-backups}"
KEEP_DAYS="${KEEP_DAYS:-14}"
ENV_FILE="${ENV_FILE:-.env.production}"
read -r -a COMPOSE_EXTRA <<< "${COMPOSE_ARGS--f docker-compose.prod.yml --env-file .env.production}"
COMPOSE=(docker compose ${COMPOSE_EXTRA[@]+"${COMPOSE_EXTRA[@]}"})

log() { echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) $*"; }
fail() { log "backup failed: $*" >&2; exit 1; }

mkdir -p "$BACKUP_DIR"
chmod 700 "$BACKUP_DIR"
BACKUP_ABS="$(cd "$BACKUP_DIR" && pwd)"

# --- database ---
file="$BACKUP_DIR/checkin-$(date -u +%Y%m%d-%H%M%S).dump"
# Custom format (-Fc): compressed, and restorable with pg_restore.
if ! "${COMPOSE[@]}" exec -T postgres pg_dump -U checkin -d checkin -Fc > "$file.tmp"; then
  rm -f "$file.tmp"
  fail "pg_dump"
fi
# A dump that pg_restore can't list is useless: check before keeping it.
if ! "${COMPOSE[@]}" exec -T postgres pg_restore --list < "$file.tmp" > /dev/null; then
  rm -f "$file.tmp"
  fail "the dump is not readable by pg_restore"
fi
mv "$file.tmp" "$file"
chmod 600 "$file"
log "database: $file ($(du -h "$file" | cut -f1))"
find "$BACKUP_DIR" -name 'checkin-*.dump' -mtime +"$KEEP_DAYS" -delete

# --- photos ---
driver=$(grep -E '^STORAGE_DRIVER=' "$ENV_FILE" 2>/dev/null | tail -1 | cut -d= -f2- | tr -d '"' | tr '[:upper:]' '[:lower:]' || true)
if [ "${driver:-local}" = "local" ]; then
  api=$("${COMPOSE[@]}" ps -q api)
  [ -n "$api" ] || fail "the api container isn't running, so its photo volume can't be read"
  mkdir -p "$BACKUP_DIR/uploads"
  before=$(find "$BACKUP_DIR/uploads" -type f | wc -l | tr -d ' ')
  # --volumes-from mounts the api's photo volume (/app/data/uploads) read-only.
  # Only files not backed up yet are copied (photos never change); unfinished
  # uploads (.upload-*) are skipped. File names are generated ids, so the
  # loop needs no special quoting. (BusyBox "cp -Rn" would skip everything.)
  docker run --rm --volumes-from "$api:ro" -v "$BACKUP_ABS/uploads:/dst" alpine:3 sh -euc '
    cd /app/data/uploads
    find . -type f ! -name ".*" | while read -r f; do
      [ -e "/dst/$f" ] && continue
      mkdir -p "/dst/$(dirname "$f")"
      cp -p "$f" "/dst/$f.part" && mv "/dst/$f.part" "/dst/$f"
    done' || fail "copying photos"
  after=$(find "$BACKUP_DIR/uploads" -type f | wc -l | tr -d ' ')
  log "photos: $after files in $BACKUP_DIR/uploads ($((after - before)) new)"
else
  log "photos: STORAGE_DRIVER=$driver, so photos are in the bucket and not copied here (see docs/DEPLOY.md)"
fi

# --- off the server ---
if [ -n "${BACKUP_REMOTE:-}" ]; then
  command -v rclone > /dev/null || fail "BACKUP_REMOTE is set but rclone is not installed"
  # copy, not sync: dumps deleted here after KEEP_DAYS stay on the remote
  # (expire them there with a lifecycle rule).
  rclone copy "$BACKUP_DIR" "$BACKUP_REMOTE" --exclude '*.tmp' || fail "rclone copy to $BACKUP_REMOTE"
  log "copied to $BACKUP_REMOTE"
fi
