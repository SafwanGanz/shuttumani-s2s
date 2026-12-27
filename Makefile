BINARY := bin/shuttumani-s2s

.PHONY: build test clean run vet

build:
	CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o $(BINARY) ./cmd/server

test:
	CGO_ENABLED=1 go test -race -v ./...

vet:
	CGO_ENABLED=1 go vet ./...

run: build
	./$(BINARY) -config config.yaml

clean:
	rm -rf bin/
