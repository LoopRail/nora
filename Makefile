BINARY_NAME := nora
MAIN        := ./cmd/nora

.PHONY: all build run test testv test-short test-live lint fmt tidy clean

all: build

build:
	go build -o $(BINARY_NAME) $(MAIN)

# Pass arguments with ARGS, e.g. make run ARGS="chains check"
run:
	go run $(MAIN) $(ARGS)

test:
	go test ./...

testv:
	go test -v ./...

# Skips the tests that start a local chain (Anvil) and the live-network tests.
test-short:
	go test -short ./...

# Read-only tests against the real public networks; needs internet and HELIUS_API_KEY.
test-live:
	NORA_LIVE=1 go test $(MAIN)/internal/e2e -run TestLive -v

lint:
	@command -v golangci-lint >/dev/null 2>&1 || { echo "golangci-lint not installed"; exit 1; }
	golangci-lint run ./...

fmt:
	gofmt -s -w .

tidy:
	go mod tidy

clean:
	rm -f $(BINARY_NAME)
