# AutoPanel. Tests run in a disposable container (tests never touch the
# developer's environment); build, vet and fmt run on the host.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
# The site kit's image, by its digest (name@sha256:…): a release names the image
# it published in the binary. Empty, a build names none, and a host names one
# with AUTOPANEL_SITE_KIT.
SITE_KIT ?=
LDFLAGS := -s -w -X github.com/yongjohnlee80/autopanel/app.Version=$(VERSION) \
  $(if $(SITE_KIT),-X github.com/yongjohnlee80/autopanel/app.SiteKit=$(SITE_KIT))
GO      ?= go
GOIMAGE ?= golang:1.26
ARCH    ?= amd64
# What the browser applications are built in: the site kit's Node, by its digest.
NODEIMAGE ?= docker.io/library/node:24-bookworm-slim@sha256:dc26ae92c9fb15cf6b1d63e20f0944b2efe0f115b20e00be48fb23fceb061c54
DIST    := bin/autopanel-$(VERSION)-linux-$(ARCH)
AGENT   := bin/autopanel-agent-$(VERSION)-linux-$(ARCH)

.PHONY: build build-linux apps dist dist-agent release vet fmt fmt-check test shellcheck check clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/autopanel ./cmd/autopanel

build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/autopanel ./cmd/autopanel

# The browser applications' pages (apps/), tested, built and checked in a container, from the
# lock file's packages alone and with no package's install script run. They are left in
# apps/dist, where dist takes them from.
apps:
	docker run --rm -u "$$(id -u):$$(id -g)" -e HOME=/tmp -v "$(CURDIR)/apps":/apps -w /apps $(NODEIMAGE) \
	  sh -ec 'npm ci --no-audit --no-fund; npm test; npm run build'

# The release tarball install.sh downloads or runs from: binary, scripts and units side by
# side, with the checksum install.sh verifies.
dist: build-linux
	install -m 0755 install.sh uninstall.sh $(DIST)/
	install -m 0644 deploy/autopanel-core.service deploy/autopanel-gate.service deploy/autopanel-site.service deploy/autopanel-drive.service deploy/autopanel-mail.service deploy/autopanel.env.example $(DIST)/
	if [ -f apps/dist/app/index.html ]; then mkdir -p $(DIST)/apps && cp -R apps/dist/. $(DIST)/apps/; \
	  else echo "no pages: run 'make apps' first to have them in the tarball" >&2; fi
	tar -C bin -czf $(DIST).tar.gz $(notdir $(DIST))
	cd bin && sha256sum $(notdir $(DIST)).tar.gz > $(notdir $(DIST)).tar.gz.sha256
	@echo $(DIST).tar.gz

# The tunnel agent's tarball: its binary, its unit and its installer, for the machine at the
# far end of a tunnel, which may be of another architecture than the server.
dist-agent:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) $(GO) build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(AGENT)/autopanel-agent ./cmd/autopanel-agent
	install -m 0755 install-agent.sh $(AGENT)/
	install -m 0644 deploy/autopanel-agent.service $(AGENT)/
	tar -C bin -czf $(AGENT).tar.gz $(notdir $(AGENT))
	cd bin && sha256sum $(notdir $(AGENT)).tar.gz > $(notdir $(AGENT)).tar.gz.sha256
	@echo $(AGENT).tar.gz

# Every tarball a release publishes (the release workflow runs this with VERSION set to the tag).
release:
	test -f apps/dist/app/index.html && test -f apps/dist/admin/index.html # make apps, first: a release has its pages
	$(MAKE) dist ARCH=amd64
	$(MAKE) dist ARCH=arm64
	$(MAKE) dist-agent ARCH=amd64
	$(MAKE) dist-agent ARCH=arm64

vet:
	$(GO) vet ./...

fmt:
	gofmt -w .

fmt-check:
	test -z "$$(gofmt -l .)"

test:
	docker run --rm -v "$(CURDIR)":/src:ro -w /src -e GOFLAGS=-mod=readonly \
	  -e HOME=/tmp/home -e GOCACHE=/tmp/gocache -e GOMODCACHE=/tmp/gomod \
	  $(GOIMAGE) go test -count=1 -race ./...

shellcheck:
	shellcheck -s sh install.sh uninstall.sh install-agent.sh

check: fmt-check vet shellcheck test

clean:
	rm -rf bin coverage.out
