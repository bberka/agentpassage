BINARY := apx
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null)
LDFLAGS := -s -w -X github.com/bberka/agentpassage/internal/gateway.Commit=$(COMMIT)
BUILD_FLAGS := -trimpath -buildvcs=false
INSTALL_DIR ?= $(HOME)/.local/bin

.PHONY: build install test clean size cross bench

build:
	CGO_ENABLED=0 go build $(BUILD_FLAGS) -ldflags="$(LDFLAGS)" -o $(BINARY) ./cmd/apx

install: build
	mkdir -p $(INSTALL_DIR)
	install -m 0755 $(BINARY) $(INSTALL_DIR)/$(BINARY)
	@echo "Installed $(BINARY) -> $(INSTALL_DIR)/$(BINARY)"

test:
	go test -race ./...

# Everything CI checks. Run it before committing.
.PHONY: check deploy
check:
	@out="$$(gofmt -l cmd internal)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	go vet ./...
	go test -race ./...
	GOOS=darwin go build ./...
	GOOS=windows go build ./...

# Static analysis and known-vulnerability scan. Needs network for the vuln DB,
# so it is not part of check. Both tools are pinned to their latest releases,
# which declare Go 1.26, so CI runs this job on the stable Go release.
.PHONY: hooks
hooks:
	git config core.hooksPath .githooks

.PHONY: lint
lint:
	go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
	go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...

# Install the committed, pushed build and verify the running service (Linux).
deploy:
	./scripts/deploy.sh

bench:
	go test -bench=. -benchmem ./internal/privacy ./internal/router ./internal/usage

size: build
	@ls -lh $(BINARY)

cross:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build $(BUILD_FLAGS) -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-linux-amd64   ./cmd/apx
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build $(BUILD_FLAGS) -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-linux-arm64   ./cmd/apx
	CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build $(BUILD_FLAGS) -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-darwin-amd64  ./cmd/apx
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build $(BUILD_FLAGS) -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-darwin-arm64  ./cmd/apx
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build $(BUILD_FLAGS) -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-windows-amd64.exe ./cmd/apx
	CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build $(BUILD_FLAGS) -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-windows-arm64.exe ./cmd/apx

clean:
	rm -rf $(BINARY) dist
