TAG := $(shell git describe --tags --abbrev=0 2>/dev/null || echo dev)
HASH := $(shell git rev-parse --short HEAD 2>/dev/null)
VERSION := $(TAG)$(if $(HASH),-$(HASH))

.PHONY: build
build:
	CGO_ENABLED=0 go build -buildvcs=false -ldflags "-X main.version=$(VERSION)" -o bin/nsql ./cmd/nsql
