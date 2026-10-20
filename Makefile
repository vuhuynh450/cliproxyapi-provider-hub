GO ?= go
VERSION ?= 0.1.0-dev
SO := provider-hub.so
LDFLAGS := -X github.com/vuhuynh450/cliproxyapi-provider-hub/internal/cliproxy.PluginVersion=$(VERSION) \
           -X main.pluginVersion=$(VERSION)

.PHONY: build test vet tidy integration smoke poc clean

build:
	CGO_ENABLED=1 $(GO) build -buildmode=c-shared -ldflags '$(LDFLAGS)' -o $(SO) ./cmd/provider-hub

test:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

tidy:
	$(GO) mod tidy

# Integration regression against the ROOT build. Pass MODE=save for the
# host.auth.save path.
integration: build
	bash poc/run_poc.sh -so $(CURDIR)/$(SO) -mode $(or $(MODE),files)

# Out-of-host smoke test via the Direct transport (needs a mock upstream,
# e.g. poc/mocks running on :9901).
smoke:
	$(GO) build -o bin/hub-smoke ./cmd/hub-smoke
	bin/hub-smoke $(ARGS)

poc:
	bash poc/run_poc.sh

clean:
	rm -f $(SO) provider-hub.h bin/hub-smoke
