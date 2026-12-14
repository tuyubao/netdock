GO ?= go

.PHONY: fmt test vet verify build check proto-check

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

# Regenerate internal/xraypb from the pinned Xray-core sources. The script
# verifies the upstream archive, the .proto files and the generated files
# against internal/xraypb/manifest.json before writing anything.
proto-check:
	tools/scripts/generate.sh

check: fmt test vet verify

# Keep compilers and test workers from competing for RAM on small hosts.
.PHONY: check-console-lowmem
check-console-lowmem:
	GOMEMLIMIT=192MiB GOMAXPROCS=2 $(GO) test -p 1 ./internal/control ./internal/api
	cd web && npm test -- --pool=forks --poolOptions.forks.singleFork=true --testTimeout=20000
	cd web && npm run build
