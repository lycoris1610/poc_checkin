.PHONY: help up down logs tidy build build-dev run test vet fmt swagger postman migrate-up migrate-down migrate-status db-shell prod-up prod-down prod-logs prod-ps prod-backup

help: ## Show targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  %-16s %s\n", $$1, $$2}'

up: ## Build and start postgres, migrations and api
	docker compose up -d --build

down: ## Stop containers (keeps data)
	docker compose down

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

test: ## Run unit tests
	go test ./...

vet: ## go vet (with and without the swagger tag)
	go vet ./...
	go vet -tags swagger ./...

fmt: ## gofmt
	gofmt -w .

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

prod-backup: ## [VPS] Dump the production database into backups/
	scripts/backup.sh
