VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null)
# Commit time, not build time, so builds stay reproducible.
BUILD_DATE ?= $(shell git log -1 --format=%cI 2>/dev/null)
LDFLAGS := -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildDate=$(BUILD_DATE)

.PHONY: generate build test lint docker check-generated

generate: ## Regenerate Go code from api/openapi.yaml
	go generate ./internal/api

build:
	go build -ldflags "$(LDFLAGS)" -o bin/tesymate-server ./cmd/tesymate-server

# With TESYMATE_TEST_DATABASE_URL set, the *_db_test.go tests run too. They drop and recreate the
# tesymate schema of that one database, so packages then run one at a time (-p 1).
test:
	go test -race $(if $(TESYMATE_TEST_DATABASE_URL),-p 1) ./...

lint:
	go vet ./...

check-generated: generate ## Fails if api.gen.go is out of date with the spec
	git diff --exit-code internal/api/api.gen.go

docker:
	docker buildx build --platform linux/amd64,linux/arm64 --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILD_DATE=$(BUILD_DATE) -t tesymate/server:$(VERSION) .
