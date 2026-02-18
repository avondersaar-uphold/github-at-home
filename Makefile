.PHONY: all build build-service build-agent test vet lint proto clean docker docker-service docker-agent deploy up up-seed down run-agent seed-job

BINARY_SERVICE = github-at-home
BINARY_AGENT   = github-at-home-agent
OUT_DIR        = bin

all: vet build

## Build

build: build-service build-agent

build-service:
	go build -o $(OUT_DIR)/$(BINARY_SERVICE) ./cmd/github-at-home/

build-agent:
	go build -o $(OUT_DIR)/$(BINARY_AGENT) ./cmd/github-at-home-agent/

## Test & Lint

test:
	go test ./...

test-v:
	go test -v ./...

test-race:
	go test -race ./...

vet:
	go vet ./...

lint: vet
	@which golangci-lint > /dev/null 2>&1 || { echo "golangci-lint not installed"; exit 1; }
	golangci-lint run ./...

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

## Tidy & Clean

tidy:
	go mod tidy

clean:
	rm -rf $(OUT_DIR)
