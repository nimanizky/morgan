-include .env
export

MORGAN_DATABASE_URL ?= postgres://morgan:$(POSTGRES_PASSWORD)@127.0.0.1:5432/morgan?sslmode=disable
MORGAN_EML_DIR ?= ./inbox

.PHONY: db run ingest test gmail-login app proto
db:      ## start Postgres in Docker
	docker compose up -d db
run:     ## serve MCP (/mcp) and RPC on http://127.0.0.1:8080
	go run ./cmd/morgan serve
ingest:  ## process .eml files in ./inbox
	go run ./cmd/morgan ingest
gmail-login: ## link the finance Gmail account
	go run ./cmd/morgan gmail-login
app:     ## build and (re)start the server in Docker
	docker compose --profile app up -d --build --wait app
proto:   ## regenerate gen/ from proto/
	go run github.com/bufbuild/buf/cmd/buf@latest generate
test:
	go vet ./... && go test ./...
