VERSION := $(shell git describe --tags --always --dirty)
LDFLAGS := -ldflags "-X main.version=$(VERSION)"

.PHONY: build test vet check install

build:
	go build $(LDFLAGS) -o ./bin/mio ./cmd/mio

test:
	go test ./...

vet:
	go vet ./...

check: test vet
	go test -race ./...

install:
	GOBIN=$$HOME/.local/bin go install $(LDFLAGS) ./cmd/mio
