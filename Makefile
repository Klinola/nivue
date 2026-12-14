VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
PLATFORMS := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64

.PHONY: build test dist clean

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o nivue ./cmd/nivue

test:
	go vet ./...
	go test -race ./...

dist:
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=; [ $$os = windows ] && ext=.exe; \
		echo "dist/nivue_$${os}_$${arch}$$ext"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' \
			-o dist/nivue_$${os}_$${arch}$$ext ./cmd/nivue || exit 1; \
	done

clean:
	rm -rf dist nivue
