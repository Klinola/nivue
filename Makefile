VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
PLATFORMS := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64

.PHONY: build app test dist clean

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o nivue ./cmd/nivue

# The desktop app for Windows; cross-compiles from any OS.
# The icon and version resources are generated, not committed.
RESVERSION := $(shell git describe --tags --abbrev=0 2>/dev/null | sed 's/^v//' || true)
app:
	go run ./tools/winres -icon app/icon-512.png -version $(or $(RESVERSION),0.0.0) -o app/rsrc_windows_amd64.syso
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags '$(LDFLAGS) -H windowsgui' -o dist/nivue-app.exe ./app

# Wails needs GTK through cgo on Linux; the purego tag avoids it for tests.
test:
	go vet ./cmd/... ./internal/...
	go test -race ./cmd/... ./internal/...
	CGO_ENABLED=0 go vet -tags purego ./app
	CGO_ENABLED=0 go test -tags purego ./app

dist:
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=; [ $$os = windows ] && ext=.exe; \
		echo "dist/nivue_$${os}_$${arch}$$ext"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' \
			-o dist/nivue_$${os}_$${arch}$$ext ./cmd/nivue || exit 1; \
	done

clean:
	rm -rf dist nivue
