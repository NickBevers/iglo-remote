VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
LINUX_BUILD := GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath
ENCODER_DIR := dist/iglo-encoder-$(VERSION)-linux-amd64

.PHONY: build encoder test race fmt-check vet

build:
	$(LINUX_BUILD) -ldflags "$(LDFLAGS)" -o dist/iglo-encoder ./cmd/iglo-encoder
	$(LINUX_BUILD) -ldflags "-s -w" -o dist/iglo-videotools ./cmd/iglo-videotools

encoder:
	$(LINUX_BUILD) -ldflags "$(LDFLAGS)" -o $(ENCODER_DIR)/iglo-encoder ./cmd/iglo-encoder
	install -m 0644 deploy/encoder/iglo-encoder.service $(ENCODER_DIR)/

test:
	go test ./...

race:
	go test -race ./...

fmt-check:
	@files=$$(gofmt -l .) && { test -z "$$files" || { echo "$$files"; exit 1; }; }

vet:
	go vet ./...
