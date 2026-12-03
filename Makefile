SHELL := /bin/bash

DATABASE_URL ?= postgres://shotline:shotline@localhost:5432/shotline?sslmode=disable
export DATABASE_URL
export PUBSUB_EMULATOR_HOST ?= localhost:8085
export GCP_PROJECT_ID ?= shotline-local
# Local only: a fixed secret keeps watch links working across API restarts.
# Deployments set their own from a secret manager.
export LIVE_TOKEN_SECRET ?= local-dev-only-not-a-secret
# Traces go to the Jaeger container from `make up` (http:// means no TLS).
export OTEL_EXPORTER_OTLP_ENDPOINT ?= http://localhost:4317

# Workaround for macOS machines whose Command Line Tools linker is older than
# the installed SDK ("tapi error: unknown architecture arm64e.x1" when linking
# cgo/race binaries): link against Xcode's own SDK instead. No-op elsewhere.
XCODE_SDK := /Applications/Xcode.app/Contents/Developer/Platforms/MacOSX.platform/Developer/SDKs/MacOSX.sdk
ifeq ($(shell uname),Darwin)
ifneq ($(wildcard $(XCODE_SDK)),)
export SDKROOT ?= $(XCODE_SDK)
endif
endif

.PHONY: up down migrate generate run-api run-processor device demo load replay-dlq test test-short eval lint fmt demo-on demo-off demo-status openapi-lint

up: ## start postgres, pubsub emulator and jaeger, and apply migrations
	docker compose up -d --wait postgres
	docker compose up -d pubsub jaeger
	$(MAKE) migrate

down:
	docker compose down

migrate:
	go run ./cmd/shotctl migrate

generate: ## regenerate type-safe query code from db/queries
	sqlc generate

run-api:
	go run ./cmd/ingest-api

run-processor: ## outbox relay + consumers (needs the pubsub emulator from `make up`)
	PORT=8081 go run ./cmd/processor

replay-dlq: ## republish dead-lettered messages after fixing their cause
	go run ./cmd/shotctl replay-dlq

device: ## create a demo athlete + device and print its API key
	go run ./cmd/shotctl create-device -athlete "Demo Golfer" -device "Bay 1"

demo: ## fake launch monitor: new device, a live session, prints a link to watch it (needs run-api + run-processor)
	@key=$$(go run ./cmd/shotctl create-device -athlete "Demo Golfer" -device "Bay 1" | awk '/^api_key:/ {print $$2}'); \
	go run ./cmd/simulator -key "$$key" $(DEMO_ARGS)

load: ## k6 load test of the ingest path: 50 bays at once (needs run-api + run-processor and k6)
	@key=$$(go run ./cmd/shotctl create-device -athlete "Load Test" -device "Bay L" | awk '/^api_key:/ {print $$2}'); \
	SHOTLINE_API_KEY="$$key" k6 run $(K6_ARGS) loadtest/shots.js

test: ## all tests, including Docker-backed integration tests
	go test -race -count=1 ./...

test-short: ## unit tests only, no Docker needed
	go test -race -count=1 -short ./...

lint:
	golangci-lint run

openapi-lint: ## lint openapi/openapi.yaml (needs Node for npx)
	npx -y @redocly/cli@2.87.0 lint --config openapi/redocly.yaml openapi/openapi.yaml

fmt:
	gofmt -w .

eval: ## coach chat eval against the real model (costs money; needs OPENAI_API_KEY)
	SHOTLINE_EVAL=1 go test -count=1 -run TestEval -v ./internal/chat

# The hosted demo (ADR 0017). Its processor runs on free hours that last
# about half a month, so it is on only while the demo is in use. While it is
# off, pages and stored sessions still work; new shots wait in the outbox.
demo-on: ## hosted demo: start the processor (needs the Vercel CLI, logged in and linked)
	vercel daemons scale processor fra1=1

demo-off: ## hosted demo: stop the processor
	vercel daemons scale processor fra1=0

demo-status: ## hosted demo: is the processor running?
	vercel daemons inspect processor
