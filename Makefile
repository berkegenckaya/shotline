SHELL := /bin/bash

DATABASE_URL ?= postgres://shotline:shotline@localhost:5432/shotline?sslmode=disable
export DATABASE_URL
export PUBSUB_EMULATOR_HOST ?= localhost:8085
export GCP_PROJECT_ID ?= shotline-local

# Workaround for macOS machines whose Command Line Tools linker is older than
# the installed SDK ("tapi error: unknown architecture arm64e.x1" when linking
# cgo/race binaries): link against Xcode's own SDK instead. No-op elsewhere.
XCODE_SDK := /Applications/Xcode.app/Contents/Developer/Platforms/MacOSX.platform/Developer/SDKs/MacOSX.sdk
ifeq ($(shell uname),Darwin)
ifneq ($(wildcard $(XCODE_SDK)),)
export SDKROOT ?= $(XCODE_SDK)
endif
endif

.PHONY: up down migrate generate run-api device test lint fmt

up: ## start postgres + pubsub emulator and apply migrations
	docker compose up -d --wait postgres
	docker compose up -d pubsub
	$(MAKE) migrate

down:
	docker compose down

migrate:
	go run ./cmd/shotctl migrate

generate: ## regenerate type-safe query code from db/queries
	sqlc generate

run-api:
	go run ./cmd/ingest-api

device: ## create a demo athlete + device and print its API key
	go run ./cmd/shotctl create-device -athlete "Demo Golfer" -device "Bay 1"

test:
	go test -race -count=1 ./...

lint:
	golangci-lint run

fmt:
	gofmt -w .
