VERSION := $(shell git describe --tags --always --dirty)
LDFLAGS := -ldflags "-X main.version=$(VERSION)"
BIN := mio-go

.PHONY: build test vet check install

build:
	go build $(LDFLAGS) -o ./bin/$(BIN) ./cmd/mio

test:
	go test ./...

vet:
	go vet ./...

check: test vet
	go test -race ./...

install: build
	install -m 0755 ./bin/$(BIN) $$HOME/.local/bin/$(BIN)
