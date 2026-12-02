SHELL := /bin/bash

DATABASE_URL ?= postgres://shotline:shotline@localhost:5432/shotline?sslmode=disable
export DATABASE_URL
export PUBSUB_EMULATOR_HOST ?= localhost:8085
export GCP_PROJECT_ID ?= shotline-local

.PHONY: up down migrate generate run-api test lint fmt

up: ## start postgres + pubsub emulator and apply migrations
	docker compose up -d --wait postgres
	docker compose up -d pubsub
	$(MAKE) migrate

down:
	docker compose down

migrate:
	goose -dir db/migrations postgres "$(DATABASE_URL)" up

generate: ## regenerate type-safe query code from db/queries
	sqlc generate

run-api:
	go run ./cmd/ingest-api

test:
	go test -race -count=1 ./...

lint:
	golangci-lint run

fmt:
	gofmt -w .
