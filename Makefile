HOST_GO := $(shell command -v go 2>/dev/null)
UID := $(shell id -u)
GID := $(shell id -g)
GO_IMAGE ?= golang:1.24-alpine
PKG ?= ./...
TEST_FLAGS ?= -count=1

ifeq ($(HOST_GO),)
GO_ENV_FLAGS := $(if $(TEST_DATABASE_URL),-e TEST_DATABASE_URL,)
GO_RUN = docker run --rm --network host \
	-u $(UID):$(GID) \
	-v "$(CURDIR):/src" \
	-v cloudex-gocache:/go/pkg/mod \
	-v cloudex-gobuild:/go-build \
	-e GOPATH=/tmp/go \
	-e GOCACHE=/go-build \
	-e GOMODCACHE=/go/pkg/mod \
	-e HOME=/tmp \
	$(GO_ENV_FLAGS) \
	-w /src $(GO_IMAGE) go
else
GO_RUN = $(HOST_GO)
endif

.PHONY: _go-cache-init test-backend test-frontend build-frontend vet tidy

_go-cache-init:
ifeq ($(HOST_GO),)
	@docker run --rm -u $(UID):$(GID) \
		-v cloudex-gocache:/go/pkg/mod \
		-v cloudex-gobuild:/go-build \
		$(GO_IMAGE) sh -c 'test -w /go/pkg/mod && test -w /go-build' 2>/dev/null || \
	docker run --rm \
		-v cloudex-gocache:/go/pkg/mod \
		-v cloudex-gobuild:/go-build \
		$(GO_IMAGE) sh -c 'mkdir -p /go/pkg/mod /go-build && chown -R $(UID):$(GID) /go/pkg/mod /go-build'
endif

test-backend: _go-cache-init
	$(GO_RUN) test $(TEST_FLAGS) $(PKG)

vet: _go-cache-init
	$(GO_RUN) vet $(PKG)

tidy: _go-cache-init
	$(GO_RUN) mod tidy

test-frontend:
	npm --prefix web test -- --run

build-frontend:
	npm --prefix web run build
