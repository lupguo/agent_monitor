.PHONY: build test plugin e2e version bump release

# The version is read at recipe time so `make release` (bump then build) is correct.
build:
	go build -ldflags "-X main.version=$$(cat VERSION)" -o bin/agent-monitor ./cmd/agent-monitor

test:
	go test ./...

plugin: sync-version build
	mkdir -p plugins/claude-code/bin plugins/grok/bin
	cp bin/agent-monitor plugins/claude-code/bin/agent-monitor
	cp bin/agent-monitor plugins/grok/bin/agent-monitor

sync-version:
	./scripts/sync-version.sh

# make bump           -> patch (0.1.0 -> 0.1.1)
# make bump LEVEL=minor
bump:
	./scripts/bump-version.sh $(or $(LEVEL),patch)

# Bump the patch version, rebuild and refresh the plugin binary.
release: bump plugin

version:
	@cat VERSION

e2e:
	go test -tags e2e ./test/e2e/...
