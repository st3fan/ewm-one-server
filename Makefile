VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

.PHONY: build test vet check clean install

build:
	go build -ldflags "$(LDFLAGS)" -o ewm-one-server .

test:
	go test -race ./...

vet:
	go vet ./...
	gofmt -l .

# What every change should pass before it lands.
check: vet test
	govulncheck ./...

install: build
	install -m 755 ewm-one-server /usr/local/bin/ewm-one-server

clean:
	rm -f ewm-one-server
