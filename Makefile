GO ?= go

.PHONY: fmt test vet verify build check

fmt:
	gofmt -w cmd internal

test:
	$(GO) test ./... -count=1

vet:
	$(GO) vet ./...

verify:
	$(GO) mod verify

build:
	$(GO) build -o bin/netdock ./cmd/netdock

check: fmt test vet verify
