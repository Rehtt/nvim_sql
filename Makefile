.PHONY: build
build:
	go build -buildvcs=false -o bin/nsql ./cmd/nsql
