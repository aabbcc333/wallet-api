.PHONY: run test check build demo

run:
	go run ./cmd/wallet -demo

test:
	go test -race ./...

check:
	go vet ./...

build:
	go build -o bin/wallet ./cmd/wallet

demo:
	python3 scripts/demo.py
