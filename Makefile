.PHONY: build test plugin e2e

build:
	go build -o bin/agent-monitor ./cmd/agent-monitor

test:
	go test ./...

plugin: build
	mkdir -p plugins/claude-code/bin
	cp bin/agent-monitor plugins/claude-code/bin/agent-monitor

e2e:
	go test -tags e2e ./test/e2e/...
