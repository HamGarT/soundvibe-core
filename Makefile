# Atajos de desarrollo. Todo lo que necesita Go o herramientas externas corre
# dentro de contenedores, asi que no hace falta tener Go, sqlc ni migrate
# instalados en la maquina: solo Docker.

GO_IMAGE      := golang:1.25-alpine
SQLC_IMAGE    := sqlc/sqlc:latest
MIGRATE_IMAGE := migrate/migrate:v4.18.1
PWD_MOUNT     := $(CURDIR):/src
GOMOD_CACHE   := sv-core-gomod:/go/pkg/mod

TEST_NET := sv-test-net
TEST_PG  := sv-test-pg
TEST_DSN := postgres://soundvibe:test-password@$(TEST_PG):5432/soundvibe_core_test?sslmode=disable

DOCKER_GO := docker run --rm -v "$(PWD_MOUNT)" -v "$(GOMOD_CACHE)" -w /src $(GO_IMAGE)

.PHONY: help
help: ## Muestra esta ayuda
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) \
		| awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

.PHONY: sqlc
sqlc: ## Regenera el codigo de sqlc desde las queries .sql
	docker run --rm -v "$(PWD_MOUNT)" -w /src $(SQLC_IMAGE) generate

.PHONY: tidy
tidy: ## Ordena go.mod / go.sum
	$(DOCKER_GO) go mod tidy

.PHONY: build
build: ## Compila todos los paquetes
	$(DOCKER_GO) go build ./...

.PHONY: vet
vet: ## Corre go vet
	$(DOCKER_GO) go vet ./...

.PHONY: fmt
fmt: ## Formatea el codigo
	$(DOCKER_GO) gofmt -l -w .

.PHONY: test-db-up
test-db-up: ## Levanta el Postgres efimero para los tests
	-docker network create $(TEST_NET)
	-docker rm -f $(TEST_PG)
	docker run -d --name $(TEST_PG) --network $(TEST_NET) \
		-e POSTGRES_DB=soundvibe_core_test \
		-e POSTGRES_USER=soundvibe \
		-e POSTGRES_PASSWORD=test-password \
		postgres:16-alpine
	@echo "esperando a que Postgres acepte conexiones..."
	@until docker exec $(TEST_PG) pg_isready -U soundvibe -q; do sleep 1; done

.PHONY: test-db-down
test-db-down: ## Borra el Postgres de tests
	-docker rm -f $(TEST_PG)

.PHONY: test
test: ## Corre toda la suite (necesita make test-db-up antes)
	docker run --rm --network $(TEST_NET) -v "$(PWD_MOUNT)" -v "$(GOMOD_CACHE)" -w /src \
		-e TEST_DATABASE_URL="$(TEST_DSN)" $(GO_IMAGE) go test ./...

.PHONY: test-ci
test-ci: test-db-up test ## Levanta la BD, corre la suite y limpia
	$(MAKE) test-db-down

.PHONY: migrate-up
migrate-up: ## Aplica las migraciones pendientes al stack de docker compose
	docker compose --profile tools run --rm migrate up

.PHONY: migrate-down
migrate-down: ## Revierte la ultima migracion
	docker compose --profile tools run --rm migrate down 1

.PHONY: smoke
smoke: ## Corre el smoke test contra los dos stacks levantados
	@INTERNAL_API_KEY=$$(grep ^INTERNAL_API_KEY= .env | cut -d= -f2-) ./scripts/smoke-test.sh

.PHONY: up
up: ## Levanta el stack (BD + API)
	docker compose up -d --build

.PHONY: down
down: ## Baja el stack conservando los datos
	docker compose down

.PHONY: logs
logs: ## Sigue los logs de la API
	docker compose logs -f core-api
