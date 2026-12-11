# make help 로 목록을 본다. 무거운 일(test-all, image)은 nice 로 우선순위를 낮춰 돌린다.
SHELL := /bin/bash
.DEFAULT_GOAL := help

# 맥북 colima 에서 testcontainers 가 Docker 를 찾게 한다 (다른 환경에서는 비어 있어도 된다)
COLIMA_SOCK := $(HOME)/.colima/default/docker.sock
ifneq ($(wildcard $(COLIMA_SOCK)),)
export DOCKER_HOST ?= unix://$(COLIMA_SOCK)
export TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE ?= /var/run/docker.sock
endif

-include .env
export

.PHONY: help
help: ## 이 목록
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  %-10s %s\n", $$1, $$2}'

.PHONY: up
up: ## 로컬 Postgres·Redis 띄우기
	docker compose up -d

.PHONY: down
down: ## 로컬 Postgres·Redis 내리기
	docker compose down

.PHONY: run
run: ## 서버 실행 (localhost:8080)
	go run ./cmd/server

.PHONY: migrate
migrate: ## 로컬 DB 스키마 올리기 (Kotlin 서버와 DB 를 나눠 쓰는 환경에서는 돌리지 않는다)
	go run ./cmd/migrate

.PHONY: test
test: ## 빠른 테스트 (컨테이너 시험 제외)
	go test -short ./...

.PHONY: test-all
test-all: ## 전체 테스트 (Postgres 컨테이너 포함)
	nice -n 10 go test -race ./...

.PHONY: lint
lint: ## golangci-lint
	golangci-lint run

.PHONY: fmt
fmt: ## 포맷 맞추기
	golangci-lint fmt

.PHONY: sqlc
sqlc: ## db/queries 로 internal/store 코드 다시 만들기
	sqlc generate

.PHONY: openapi
openapi: ## 코드에서 api/openapi.yaml 다시 뽑기 (핸들러를 바꾼 뒤)
	go test ./internal/httpapi -run TestOpenAPIFile -update

.PHONY: build
build: ## bin/ 에 실행 파일 만들기
	go build -o bin/ ./cmd/...

.PHONY: image
image: ## 지금 기계 아키텍처로 이미지 만들기 (멀티 아키텍처는 CI 가 확인)
	nice -n 10 docker build -t kukie-api:local .
