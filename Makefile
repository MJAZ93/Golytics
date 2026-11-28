# make install   → builds the Linux server binaries, embeds them in the laptop binary and
#                  installs it (so `golytics install HOST` works from anywhere)
# make test
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
BIN     := internal/embedded/bin
PREFIX  ?= $(shell go env GOPATH)/bin

.PHONY: install servers test clean

install: servers
	go build -ldflags "$(LDFLAGS)" -o $(PREFIX)/golytics ./cmd/golytics
	@echo "✓ $(PREFIX)/golytics $(VERSION)"
	@command -v golytics >/dev/null || echo "  (acrescente $(PREFIX) ao PATH)"

servers:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN)/golytics-linux-amd64 ./cmd/golytics
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN)/golytics-linux-arm64 ./cmd/golytics

test:
	go vet ./... && go test ./...

clean:
	rm -f $(BIN)/golytics-linux-*
