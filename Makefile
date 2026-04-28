.PHONY: all build build-service build-agent test test-release vet lint proto clean docker docker-service docker-agent deploy up up-seed down run-agent seed-job \
        dev-up dev-down dev-reset dev-logs dev-seed run migrate \
        integ-up integ-down integ-test

BINARY_SERVICE = github-at-home
BINARY_AGENT   = github-at-home-agent
OUT_DIR        = bin

# TAGS allows opt-in build tags (e.g. `make build TAGS=localdev` enables the
# bbolt fallback). Empty by default — production builds Aurora-only.
TAGS ?=
GOTAGS = $(if $(TAGS),-tags $(TAGS),)

all: vet build

## Build

build: build-service build-agent

build-service:
	go build $(GOTAGS) -o $(OUT_DIR)/$(BINARY_SERVICE) ./cmd/github-at-home/

build-agent:
	go build $(GOTAGS) -o $(OUT_DIR)/$(BINARY_AGENT) ./cmd/github-at-home-agent/

## Test & Lint
##
## `make test` runs with -tags localdev so unit tests can use the bbolt
## fallback (Tier 0). `make test-release` covers the Aurora-only build path.

test:
	go test -tags localdev ./...

test-release:
	go test ./...

test-v:
	go test -tags localdev -v ./...

test-race:
	go test -tags localdev -race ./...

vet:
	go vet ./...
	go vet -tags localdev ./...

lint: vet
	@which golangci-lint > /dev/null 2>&1 || { echo "golangci-lint not installed"; exit 1; }
	golangci-lint run ./...

## Migrations
##
## Migrations are embedded into the binary and run automatically on startup;
## this target is for ad-hoc development against a local Postgres only.
## Requires GAH_DB_DSN to be set.

migrate:
	@test -n "$$GAH_DB_DSN" || { echo "GAH_DB_DSN not set; source deploy/dev/env.dev"; exit 1; }
	@command -v migrate >/dev/null 2>&1 || { \
	    echo "migrate CLI not installed; install: go install github.com/golang-migrate/migrate/v4/cmd/migrate@latest"; exit 1; }
	migrate -path internal/store/migrations -database "$$GAH_DB_DSN" up

## Protobuf

proto:
	protoc --go_out=api/gen --go_opt=paths=source_relative \
	       --go-grpc_out=api/gen --go-grpc_opt=paths=source_relative \
	       --proto_path=api/proto runner.proto

## Docker

docker: docker-service docker-agent

docker-service:
	docker build -f deploy/Dockerfile.service -t github-at-home:latest .

docker-agent:
	docker build -f deploy/Dockerfile.agent -t github-at-home-agent:latest .

## Docker Compose (local testing)

up:
	docker compose up --build -d service
	@echo "Web UI: http://localhost:8080"

up-seed:
	GAH_SEED=1 docker compose up --build -d service
	@echo "Web UI: http://localhost:8080  (seeded with test data)"

down:
	docker compose down

run-agent:
	@test -n "$(JOB_ID)" || { echo "Usage: make run-agent JOB_ID=<id>"; exit 1; }
	docker compose build agent
	docker compose run --rm agent --job-id=$(JOB_ID)

## Seed test data

seed-job:
	go run ./cmd/seed-job/ -db=$(DB)

## Kubernetes

deploy:
	kubectl apply -k deploy/

## Tier 1 local dev (compose deps + host binary)
## See docs/local-dev.md.

DEV_COMPOSE = docker compose -f docker-compose.dev.yml

dev-up:
	$(DEV_COMPOSE) up -d
	@echo "postgres :5432  nats :4222  minio :9000 (console :9001)  dex :5556"
	@echo "next: source deploy/dev/env.dev && make run"

dev-down:
	$(DEV_COMPOSE) down

dev-reset:
	$(DEV_COMPOSE) down -v
	@echo "all dev volumes wiped"

dev-logs:
	$(DEV_COMPOSE) logs -f

dev-seed:
	@echo "TODO: implement cmd/seed-dev (creates alice user, hello repo, sample run)"

run:
	@command -v air >/dev/null 2>&1 || { \
	    echo "air not installed; install: go install github.com/cosmtrek/air@latest"; \
	    echo "falling back to plain go run"; \
	    set -a && . deploy/dev/env.dev && set +a && go run ./cmd/github-at-home; \
	    exit 0; \
	}
	@set -a && . deploy/dev/env.dev && set +a && air -c deploy/dev/.air.toml

## Tier 2 integration (kind cluster)

integ-up:
	@command -v kind >/dev/null 2>&1 || { echo "kind not installed: https://kind.sigs.k8s.io/"; exit 1; }
	@echo "TODO: kind create cluster + helm install postgres/nats/minio/dex + deploy service"

integ-down:
	@command -v kind >/dev/null 2>&1 || exit 0
	@echo "TODO: kind delete cluster"

integ-test:
	@echo "TODO: integration suite"

## Tidy & Clean

tidy:
	go mod tidy

clean:
	rm -rf $(OUT_DIR) tmp
