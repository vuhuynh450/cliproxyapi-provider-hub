GO ?= go

.PHONY: build vet tidy clean

build:
	CGO_ENABLED=1 $(GO) build -buildmode=c-shared -o provider-hub.so ./cmd/provider-hub

vet:
	$(GO) vet ./...

tidy:
	$(GO) mod tidy

clean:
	rm -f provider-hub.so provider-hub.h
