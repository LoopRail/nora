BINARY_NAME := nora
CMD_DIR     := ./cmd

.PHONY: all build test lint clean run api indexer

all: build

build:
	go build -o $(BINARY_NAME) .

api:
	go build -o bin/api $(CMD_DIR)/api

indexer:
	go build -o bin/indexer $(CMD_DIR)/indexer

run:
	go run .

test:
	go test ./...

testv:
	go test -v ./...

lint:
	@command -v golangci-lint >/dev/null 2>&1 || { echo "golangci-lint not installed"; exit 1; }
	golangci-lint run ./...

fmt:
	gofmt -s -w .

tidy:
	go mod tidy

clean:
	rm -f $(BINARY_NAME) bin/api bin/indexer
