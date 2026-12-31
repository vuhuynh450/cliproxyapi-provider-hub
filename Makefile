# Makefile — provider-hub (CLIProxyAPI Go plugin, buildmode=c-shared)
#
# Version policy: VERSION is the semver without the leading "v"
# (git tag v1.2.3 -> VERSION=1.2.3). It is injected into
# internal/cliproxy.PluginVersion and main.pluginVersion via -ldflags -X.
#
# Artifacts are named provider-hub-v<VERSION>.<ext>: CLIProxyAPI strips the
# "-v<semver>" suffix when deriving the plugin ID, so the plugin still
# registers as "provider-hub" (see docs/DECISIONS.md D1).
#
# Platforms (docs/research/RESEARCH-SDK.md §k):
#   linux/amd64, linux/arm64, darwin/arm64, windows/amd64 — supported.
#   darwin/amd64 — NOT supported (Go c-shared TLS slot collision, golang/go#38692).
# Release linux/amd64 builds should run inside manylinux2014 (glibc 2.17
# baseline matching the CLIProxyAPI release binary); scripts/release.sh does
# that automatically when docker is available — set MANYLINUX=0 to opt out.

# Local Go toolchain lives outside PATH on this box (~/.local/go); prepend it.
export PATH := $(HOME)/.local/go/bin:$(PATH)

GO          ?= go
VERSION     ?= 0.10.0

PKG         := github.com/vuhuynh450/cliproxyapi-provider-hub
LDFLAGS     := -X $(PKG)/internal/cliproxy.PluginVersion=$(VERSION) \
               -X main.pluginVersion=$(VERSION)

PLUGIN_BASENAME := provider-hub
SO              := $(PLUGIN_BASENAME)-v$(VERSION).so

.PHONY: build release build-all test vet tidy integration smoke poc clean plugin-package

# Local development artifact at repo root: provider-hub-v$(VERSION).so
build:
	CGO_ENABLED=1 $(GO) build -buildmode=c-shared -ldflags '$(LDFLAGS)' -o $(SO) ./cmd/provider-hub

# Release artifacts + checksums + SBOM in dist/ (see scripts/release.sh).
release:
	MANYLINUX=$(or $(MANYLINUX),auto) bash scripts/release.sh -v $(VERSION)

# Plugin-store ZIP for the host platform: dist/provider-hub_<VER>_<goos>_<goarch>.zip
# + checksums.txt (CLIProxyAPI release naming). For other platforms run
# scripts/package_plugin_store.sh on that platform's build output.
plugin-package:
	MANYLINUX=$(or $(MANYLINUX),auto) bash scripts/release.sh -v $(VERSION) --no-sbom
	@goos=$$(go env GOOS); goarch=$$(go env GOARCH); \
	ext=so; if [ "$$goos" = darwin ]; then ext=dylib; elif [ "$$goos" = windows ]; then ext=dll; fi; \
	bash scripts/package_plugin_store.sh $(VERSION) "$$goos" "$$goarch" \
		"dist/provider-hub-v$(VERSION)-$$goos-$$goarch.$$ext" dist

# Cross-build matrix; skips targets whose C toolchain is missing (c-shared
# needs a real cross CC) and verifies every artifact with file + nm.
build-all:
	bash scripts/build_all.sh -v $(VERSION)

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

# Remove build artifacts at repo root; dist/ is cleaned by scripts/release.sh
# on each run and can be wiped explicitly with "make clean DIST=1" via rm -rf.
clean:
	rm -f $(PLUGIN_BASENAME)-v*.so $(PLUGIN_BASENAME)-v*.dylib $(PLUGIN_BASENAME)-v*.dll \
	      $(PLUGIN_BASENAME).so $(PLUGIN_BASENAME).dll $(PLUGIN_BASENAME).dylib \
	      provider-hub.h bin/hub-smoke
