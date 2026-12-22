.PHONY: help up up-s3 s3-import down logs tidy build build-dev run test test-integration ci vet fmt fmt-check vuln swagger postman migrate-up migrate-down migrate-status db-shell prod-up prod-down prod-logs prod-ps prod-backup

help: ## Show targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  %-16s %s\n", $$1, $$2}'

up: ## Build and start postgres, migrations and api
	docker compose up -d --build

up-s3: ## Like up, but photos go to a local SeaweedFS bucket (S3 driver)
	STORAGE_DRIVER=s3 docker compose --profile s3 up -d --build

s3-import: ## Copy photos from the local uploads volume into the SeaweedFS bucket (same keys)
	docker compose --profile s3 run --rm --no-deps -v checkin_uploads:/src:ro --entrypoint weed seaweedfs-init \
	  filer.copy -include "*.*" /src/checkins http://seaweedfs:8888/buckets/checkin-photos/

down: ## Stop containers (keeps data)
	docker compose --profile s3 down

logs: ## Follow api logs
	docker compose logs -f api

tidy: ## Resolve dependencies and write go.sum
	go mod tidy

build: ## Build the production binary into bin/api (no Swagger)
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/api ./cmd/api

build-dev: ## Build bin/api with Swagger UI compiled in
	CGO_ENABLED=0 go build -tags swagger -o bin/api ./cmd/api

run: ## Run the api locally (needs .env and a running postgres)
	set -a && . ./.env && set +a && go run -tags swagger ./cmd/api serve

swagger: ## Regenerate OpenAPI spec in docs/swagger from handler annotations
	go tool swag fmt -g cmd/api/main.go
	go tool swag init -g cmd/api/main.go -o docs/swagger --parseInternal --outputTypes go,json,yaml

postman: ## Regenerate the Postman collection in docs/postman from the Swagger spec
	python3 scripts/swagger2postman.py docs/swagger/swagger.json docs/postman/checkin-api.postman_collection.json

test: ## Run unit tests (no Docker needed)
	go test ./...

test-integration: ## Run integration tests: real Postgres and S3 in Docker (testcontainers)
	go test -tags integration -count=1 ./...

vuln: ## Check dependencies for known vulnerabilities
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

ci: fmt-check vet ## What CI runs, locally (needs Docker)
	go test -race -count=1 ./...
	go test -tags integration -count=1 ./...

vet: ## go vet (plain, swagger and integration builds)
	go vet ./...
	go vet -tags swagger ./...
	go vet -tags integration ./...

fmt: ## gofmt
	gofmt -w .

fmt-check: ## Fail if any file needs gofmt
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "run make fmt"; exit 1; }

migrate-up: ## Apply migrations locally
	set -a && . ./.env && set +a && go run ./cmd/api migrate up

migrate-down: ## Roll back the last migration locally
	set -a && . ./.env && set +a && go run ./cmd/api migrate down

migrate-status: ## Show migration status
	set -a && . ./.env && set +a && go run ./cmd/api migrate status

db-shell: ## psql into the compose database
	docker compose exec postgres psql -U checkin -d checkin

# ---- production (on the VPS; see docs/DEPLOY.md) ----
PROD := docker compose -f docker-compose.prod.yml --env-file .env.production

prod-up: ## [VPS] Build and (re)start the production stack, running migrations
	$(PROD) up -d --build --remove-orphans

prod-down: ## [VPS] Stop the production stack (keeps data)
	$(PROD) down

prod-logs: ## [VPS] Follow production api and tunnel logs
	$(PROD) logs -f --tail 100 api cloudflared

prod-ps: ## [VPS] Show production container status
	$(PROD) ps -a

prod-backup: ## [VPS] Back up the database and photos into backups/ (and BACKUP_REMOTE)
	scripts/backup.sh
