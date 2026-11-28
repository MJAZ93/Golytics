# make install   → builds the Linux server binaries, embeds them in the laptop binary and
#                  installs it (so `golytics install HOST` works from anywhere)
# make test
# make release TAG=v0.1.0
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
BIN     := internal/embedded/bin
PREFIX  ?= $(shell go env GOPATH)/bin

.PHONY: install servers test clean release

install: servers
	go build -ldflags "$(LDFLAGS)" -o $(PREFIX)/golytics ./cmd/golytics
	@echo "✓ $(PREFIX)/golytics $(VERSION)"
	@command -v golytics >/dev/null || echo "  (acrescente $(PREFIX) ao PATH)"

servers:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN)/golytics-linux-amd64 ./cmd/golytics
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN)/golytics-linux-arm64 ./cmd/golytics

# make release TAG=v0.2.0 → tags, pushes and publishes the Linux binaries for install.sh
release: test
	@test -n "$(TAG)" || (echo "make release TAG=vX.Y.Z" && exit 1)
	git tag $(TAG) && git push origin $(TAG)
	$(MAKE) servers
	gh release create $(TAG) $(BIN)/golytics-linux-amd64 $(BIN)/golytics-linux-arm64 --title $(TAG) --generate-notes

test:
	go vet ./... && go test ./...

clean:
	rm -f $(BIN)/golytics-linux-*
