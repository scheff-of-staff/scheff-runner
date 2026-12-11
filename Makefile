VERSION ?= 0.5.3
IMAGE   ?= ghcr.io/scheff-of-staff/scheff-runner

.PHONY: build test vet check image release ship clean pii-scan

build:
	go build -trimpath -ldflags="-X main.version=$(VERSION)" -o bin/scheff-runner ./cmd/scheff-runner

test:
	go test ./...

vet:
	go vet ./...

check: vet test

# Build both architectures (amd64 servers, arm64 laptops) with buildx and push in one step (a multi-arch image
# can't be --load'ed locally). Needs `docker login ghcr.io` first.
# ghcr reads the repo link and description of a multi-arch image from
# its index, so they go there as annotations as well as image labels.
SOURCE_URL ?= $(subst ghcr.io/,https://github.com/,$(IMAGE))
# `make release` pushes; the release workflow's dry run sets it empty.
RELEASE_OUTPUT ?= --push
release:
	docker buildx build --platform linux/amd64,linux/arm64 --build-arg VERSION=$(VERSION) \
		--annotation "index:org.opencontainers.image.source=$(SOURCE_URL)" \
		--annotation "index:org.opencontainers.image.description=Research orchestrator for Scheff of Staff" \
		--annotation "index:org.opencontainers.image.licenses=Apache-2.0" \
		-t $(IMAGE):$(VERSION) -t $(IMAGE):latest $(RELEASE_OUTPUT) .

# Registry-free deploy: build an image for the server's platform and
# stream it over SSH into the server's Docker. No registry, no tokens.
# HOST is the server's SSH name: pass it (`make ship HOST=myserver`) or
# set it once in the gitignored local.mk (`HOST = myserver`).
PLATFORM ?= linux/amd64
-include local.mk
ship:
	@test -n "$(HOST)" || { echo "set HOST: make ship HOST=<server>, or HOST = <server> in local.mk"; exit 2; }
	docker buildx build --platform $(PLATFORM) --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) --load .
	docker save $(IMAGE):$(VERSION) | gzip | ssh $(HOST) 'gunzip | docker load'

# Local single-arch image for testing on this machine.
image:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) .

clean:
	rm -rf bin

# Personal-data scan (patterns in the gitignored .pii-patterns, or
# $PII_PATTERNS in CI). Prints file and line numbers, never the match.
pii-scan:
	python3 scripts/pii_scan.py --summary
