.PHONY: build tidy lint test vuln

build:
	go build -o bin/winch ./cmd/winch

tidy:
	go mod tidy
	go fix ./...
	golangci-lint fmt

lint:
	golangci-lint run

test:
	go test -race ./...

vuln:
	govulncheck ./...
