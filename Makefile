# make install   → builds the Linux server binaries, embeds them in the laptop binary and
#                  installs it (so `alwaysdevops install HOST` works from anywhere)
# make test
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
BIN     := internal/embedded/bin
PREFIX  ?= $(shell go env GOPATH)/bin

.PHONY: install servers test clean

install: servers
	go build -ldflags "$(LDFLAGS)" -o $(PREFIX)/alwaysdevops ./cmd/alwaysdevops
	@echo "✓ $(PREFIX)/alwaysdevops $(VERSION)"
	@command -v alwaysdevops >/dev/null || echo "  (acrescente $(PREFIX) ao PATH)"

servers:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN)/alwaysdevops-linux-amd64 ./cmd/alwaysdevops
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN)/alwaysdevops-linux-arm64 ./cmd/alwaysdevops

test:
	go vet ./... && go test ./...

clean:
	rm -f $(BIN)/alwaysdevops-linux-*
