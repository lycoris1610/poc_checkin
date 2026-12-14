#!/usr/bin/env bash
# Dump the production database to backups/ and delete dumps older than KEEP_DAYS.
# Run from the repository root on the VPS, by hand or from cron (see docs/DEPLOY.md):
#   scripts/backup.sh
# Restore: see "Backups" in docs/DEPLOY.md.
set -euo pipefail

cd "$(dirname "$0")/.."
BACKUP_DIR="${BACKUP_DIR:-backups}"
KEEP_DAYS="${KEEP_DAYS:-14}"
COMPOSE=(docker compose -f docker-compose.prod.yml --env-file .env.production)

mkdir -p "$BACKUP_DIR"
chmod 700 "$BACKUP_DIR"
file="$BACKUP_DIR/checkin-$(date -u +%Y%m%d-%H%M%S).dump"

# Custom format (-Fc): compressed, and restorable with pg_restore.
if ! "${COMPOSE[@]}" exec -T postgres pg_dump -U checkin -d checkin -Fc > "$file.tmp"; then
  rm -f "$file.tmp"
  echo "backup failed" >&2
  exit 1
fi
mv "$file.tmp" "$file"
chmod 600 "$file"
echo "wrote $file ($(du -h "$file" | cut -f1))"

find "$BACKUP_DIR" -name 'checkin-*.dump' -mtime +"$KEEP_DAYS" -delete
