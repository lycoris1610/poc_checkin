# Deploying to a VPS behind Cloudflare (free plan)

The API runs on one VPS with Docker Compose. The public reaches it only through a
**Cloudflare Tunnel**: `cloudflared` on the VPS opens an outbound connection to
Cloudflare, so the server needs no open ports for the app and no TLS certificates.

```
Mobile app ──HTTPS──▶ Cloudflare edge ──tunnel──▶ cloudflared ──▶ api:8080 ──▶ postgres
                     (TLS, DDoS, WAF)            └──────── VPS, compose network only ────────┘
```

Files involved:

| File | Purpose |
|---|---|
| `docker-compose.prod.yml` | Production stack: postgres, migrate, api, cloudflared. No published ports. |
| `.env.production.example` | Template for `.env.production` (secrets; never committed). |
| `scripts/backup.sh` | Database dump and photo mirror into `backups/`, optionally copied off the server with rclone. |
| `Makefile` `prod-*` targets | Shortcuts for the commands below. |

> Do **not** run the dev `docker-compose.yml` on a VPS: it publishes Postgres on port
> 5432 to the internet (Docker bypasses `ufw`), builds with Swagger and enables dev login.

## Requirements

* A VPS with Ubuntu 22.04/24.04 (or Debian 12), 1 vCPU and **2 GB RAM** recommended.
  With 1 GB, add swap (step 1) or the Go build can run out of memory.
* A domain whose DNS is managed by Cloudflare (free plan): add the site in the
  Cloudflare dashboard and switch the domain's nameservers at your registrar.
* Google OAuth client IDs for the app (see `docs/MOBILE_FLUTTER.md`).

## 1. Prepare the VPS

As root (or with `sudo`):

```bash
apt update && apt upgrade -y

# Docker Engine + compose plugin (official install script)
curl -fsSL https://get.docker.com | sh

# A deploy user that can run docker
adduser --disabled-password --gecos "" deploy
usermod -aG docker deploy
mkdir -p /home/deploy/.ssh && cp ~/.ssh/authorized_keys /home/deploy/.ssh/
chown -R deploy:deploy /home/deploy/.ssh && chmod 700 /home/deploy/.ssh

# Firewall: only SSH in. The app needs no inbound port.
ufw default deny incoming
ufw default allow outgoing
ufw allow OpenSSH
ufw enable

# Only on 1 GB VPSes: 2 GB swap so the Docker build does not run out of memory
fallocate -l 2G /swapfile && chmod 600 /swapfile && mkswap /swapfile && swapon /swapfile
echo '/swapfile none swap sw 0 0' >> /etc/fstab
```

Recommended SSH hardening in `/etc/ssh/sshd_config`, after checking you can log in as
`deploy` with your key: `PasswordAuthentication no`, `PermitRootLogin no`, then
`systemctl restart ssh`.

## 2. Create the Cloudflare Tunnel

In the Cloudflare dashboard (menu names as of writing):

1. **Zero Trust → Networks → Tunnels → Create a tunnel**, type **Cloudflared**, name it
   e.g. `checkin-prod`.
2. On the install step, copy the **token**: the long `eyJ...` string after `--token` in the
   shown command. You do not need to run that command; compose runs cloudflared.
3. **Public hostname**: subdomain `api`, your domain, **Service type** `HTTP`,
   **URL** `api:8080`. (`api` is the compose service name; cloudflared resolves it inside
   the compose network.)

Cloudflare creates the DNS record for `api.yourdomain.com` itself.

## 3. Configure and start

As `deploy`:

```bash
sudo mkdir -p /opt/checkin-api && sudo chown deploy:deploy /opt/checkin-api
git clone https://github.com/lycoris1610/poc_checkin.git /opt/checkin-api
cd /opt/checkin-api

cp .env.production.example .env.production
chmod 600 .env.production
openssl rand -hex 24      # -> POSTGRES_PASSWORD (hex only)
openssl rand -base64 48   # -> JWT_SECRET
nano .env.production      # fill every REQUIRED value, incl. CLOUDFLARE_TUNNEL_TOKEN

make prod-up              # build, migrate, start
make prod-ps              # migrate "Exited (0)", the rest "Up"
```

If the repository is private, clone with a GitHub
[deploy key](https://docs.github.com/en/authentication/connecting-to-github-with-ssh/managing-deploy-keys)
(read-only) instead of HTTPS.

Check it from your own machine:

```bash
curl https://api.yourdomain.com/healthz   # {"status":"ok"}
curl https://api.yourdomain.com/readyz    # {"status":"ready"}
```

`/swagger/*` returns 404 in production on purpose (see `docs/API.md`).

### Push notifications (optional)

Without a Firebase key the API logs pushes instead of sending them; the in-app inbox
works either way. To send real pushes:

1. Firebase console → Project settings → Service accounts → **Generate new private key**.
2. Copy it to the VPS as `secrets/fcm.json` in the repository directory. The container
   runs as uid 65532, so give that uid read access and nobody else:

   ```bash
   mkdir -p secrets && mv ~/fcm.json secrets/fcm.json
   sudo chown 65532:65532 secrets/fcm.json && sudo chmod 400 secrets/fcm.json
   ```

3. Set `FCM_CREDENTIALS_FILE=/app/secrets/fcm.json` in `.env.production` and run
   `make prod-up`. The log shows `push notifications via FCM`.

`secrets/` is in `.gitignore` and `.dockerignore`, so the key never reaches git or an
image.

## 4. Cloudflare settings for an API

For the `yourdomain.com` zone:

* **SSL/TLS → Edge Certificates**: turn on *Always Use HTTPS*; *Minimum TLS Version* 1.2.
  (The SSL/TLS encryption mode does not apply to tunnel traffic.)
* **Security → Bots**: keep **Bot Fight Mode off**. It challenges non-browser clients and
  can block the mobile app; it cannot be skipped per hostname on the free plan.
* **Caching → Cache Rules**: add a rule *Hostname equals `api.yourdomain.com`* →
  **Bypass cache**. JSON is not cached by default, but this guards against a later
  "Cache Everything" rule caching personal data.
* Optional, **Security → WAF → Rate limiting rules** (the free plan includes one rule):
  e.g. *URI Path starts with `/api/v1/auth/`*, 20 requests per 10 seconds per IP → Block.
* Request bodies over **100 MB** and responses slower than **100 s** are rejected by
  Cloudflare on the free plan. Check-in photos are far below this.

The API logs the real client IP (from `CF-Connecting-IP`) because `.env.production` sets
`TRUSTED_PLATFORM=cloudflare`. That is safe only because the API has no public port;
keep it that way.

## 5. Deploying updates

```bash
cd /opt/checkin-api
git pull
make prod-up      # rebuilds the image, runs new migrations, restarts api
make prod-logs
```

Migrations run in the `migrate` service before the API starts. Take a backup first when
a release contains migrations: `make prod-backup`.

## 6. Backups

`scripts/backup.sh` (`make prod-backup`) backs up:

* **The database**: a compressed `pg_dump` to `backups/checkin-<UTC time>.dump`. Each dump
  is checked with `pg_restore --list` before it is kept. Dumps older than 14 days
  (`KEEP_DAYS`) are deleted.
* **Photos** (with `STORAGE_DRIVER=local`): mirrored from the `checkin-prod_uploads`
  volume into `backups/uploads/`. Photos never change once stored, so each run copies
  only new ones, and nothing is ever deleted from the mirror.

Schedule it nightly as `deploy` (`crontab -e`):

```cron
15 3 * * * cd /opt/checkin-api && scripts/backup.sh >> /home/deploy/backup.log 2>&1
```

### Off the server

Backups on the VPS do not survive losing the VPS. Install [rclone](https://rclone.org/install/),
configure a remote (`rclone config`, e.g. Cloudflare R2: free tier 10 GB), and set
`BACKUP_REMOTE` in the cron line. Each run then copies `backups/` there too:

```cron
15 3 * * * cd /opt/checkin-api && BACKUP_REMOTE=r2:checkin-backups scripts/backup.sh >> /home/deploy/backup.log 2>&1
```

The copy never deletes on the remote: expire old dumps there with a lifecycle rule
(R2: bucket > Settings > Object lifecycle rules, prefix `checkin-`). Use a bucket that
only holds backups, with an API token scoped to it.

### Restore

The database (this replaces the current data):

```bash
cd /opt/checkin-api
docker compose -f docker-compose.prod.yml --env-file .env.production stop api
docker compose -f docker-compose.prod.yml --env-file .env.production exec -T postgres \
  pg_restore -U checkin -d checkin --clean --if-exists --no-owner < backups/checkin-YYYYMMDD-HHMMSS.dump
docker compose -f docker-compose.prod.yml --env-file .env.production start api
```

Photos, into the volume (keeps the API's user, uid 65532, as the owner):

```bash
docker run --rm -v checkin-prod_uploads:/u -v "$PWD/backups/uploads":/b:ro alpine \
  sh -c 'cp -Rp /b/. /u/ && chown -R 65532:65532 /u'
```

Test a restore now and then: restore a dump into a scratch database
(`createdb restore_check`, then `pg_restore -d restore_check`) and count the rows.

### Photos in a bucket

With `STORAGE_DRIVER=s3` the script skips photos: they're in the bucket. Protect them
there: turn on object versioning if your provider has it, or copy the bucket to a
second one nightly (`rclone copy`, which only adds: photos are write-once), and give the API a token limited to that
bucket with object read and write permissions only.

To set up R2: create a bucket (R2 > Create bucket), then an API token (R2 > Manage API
tokens, "Object Read & Write", scoped to that bucket), and set in `.env.production`:

```bash
STORAGE_DRIVER=s3
S3_ENDPOINT=<account-id>.r2.cloudflarestorage.com
S3_REGION=auto
S3_BUCKET=checkin-photos
S3_ACCESS_KEY_ID=<token access key id>
S3_SECRET_ACCESS_KEY=<token secret>
```

To move existing photos, copy the volume into the bucket with the same keys before
switching (rclone, from a copy such as `backups/uploads/`), then restart the API.

## 7. Operations

| Task | Command |
|---|---|
| Status | `make prod-ps` |
| Logs (api + tunnel) | `make prod-logs` |
| Stop / start | `make prod-down` / `make prod-up` |
| Database shell | `docker compose -f docker-compose.prod.yml --env-file .env.production exec postgres psql -U checkin -d checkin` |
| Disk usage | `docker system df`; clean old images with `docker image prune` |

Container logs are rotated (5 × 10 MB per container).

## Troubleshooting

| Symptom | Likely cause |
|---|---|
| Cloudflare **error 1033** | Tunnel not connected: `make prod-logs`, check `CLOUDFLARE_TUNNEL_TOKEN`. |
| Cloudflare **502 / Bad gateway** | Public hostname URL is not `api:8080`, or the api container is down. |
| `api` restarting, `config:` in logs | A REQUIRED value in `.env.production` is missing or invalid. |
| `migrate` exited non-zero | `docker compose -f docker-compose.prod.yml --env-file .env.production logs migrate` |
| `required variable POSTGRES_PASSWORD is missing` | Run compose with `--env-file .env.production` (or use the `make prod-*` targets). |
| Mobile app blocked, browser works | Bot Fight Mode is on (step 4). |
