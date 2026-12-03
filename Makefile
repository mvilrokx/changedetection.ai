.PHONY: generate test test-integration e2e e2e-wait skeleton acceptance up down

generate:
	go tool sqlc generate
	go tool templ generate

test:
	go test ./...

# The host has no route into the sandbox network, so these run in a container on it, with modules from the host's cache.
# Integration tests need the test stack: test pages, and a proxy that allows them. Pass GOFLAGS=-p=1 on hosts with
# little memory, where a parallel compile of the SDK is killed. The packages' tests run one at a time (-p 1) anyway,
# because the browser package's recycle test restarts the browser that every package shares.
# Tests that need a page nginx can't serve (a status, a stall) run their own server, which the browser reaches through
# the proxy as http://inttest:<port>/.
test-stack:
	sudo -E docker compose -f deploy/compose.yaml -f deploy/compose.test.yaml up -d --build

test-integration:
	sudo docker run --rm --name monitor-inttest --network monitor_sandbox --network-alias inttest \
		-v "$(CURDIR)":/src -w /src \
		-v "$(shell go env GOMODCACHE)":/go/pkg/mod:ro \
		-e GOPROXY=off -e GOTOOLCHAIN=local -e GOFLAGS="$(GOFLAGS)" \
		golang:1.27 go test -p 1 -tags integration ./...

# The end-to-end test: Playwright on the host drives the whole stack, with fakeclaude standing in for the Claude API and
# for a notification service, so it costs nothing and the app never reads .env. Run it as yourself, not with sudo: it
# uses sudo for Docker, and npm must not run as root. The e2e stack is its own Compose project with its own data volume,
# but it needs the production stack's port and sandbox subnet, so a running production stack is stopped first and
# started again afterwards, whatever the result. On a host with a public IP, pass PROXY_DENY_CIDRS as for make up:
# make e2e PROXY_DENY_CIDRS=203.0.113.7/32
E2E_COMPOSE = sudo -E docker compose -f deploy/compose.yaml -f deploy/compose.test.yaml -f deploy/compose.e2e.yaml

e2e:
	cd e2e && npm ci --no-audit --no-fund && npx playwright install chromium
	@prod=$$(sudo docker ps -q --filter label=com.docker.compose.project=monitor); \
	if [ -n "$$prod" ]; then echo "Stopping the production stack for the test."; sudo -E $(MAKE) down; fi; \
	$(E2E_COMPOSE) down -v; \
	$(E2E_COMPOSE) up -d --build && $(MAKE) e2e-wait && (cd e2e && npx playwright test); \
	status=$$?; \
	$(E2E_COMPOSE) down -v; \
	if [ -n "$$prod" ]; then echo "Starting the production stack again."; sudo -E $(MAKE) up || status=1; fi; \
	exit $$status

# Waits up to 90 s for the e2e stack's app and fakeclaude to answer.
e2e-wait:
	@for i in $$(seq 90); do \
		curl -fs -o /dev/null http://localhost:9999/ && curl -fs -o /dev/null http://127.0.0.1:18080/health && exit 0; \
		sleep 1; \
	done; \
	echo "The e2e stack didn't answer within 90 s."; exit 1

# One live exploration, which costs money: make skeleton ARGS='<start-url> "<question>"'. It joins the sandbox network
# for the browser and the egress network for the API. The source is read-only; screenshots go to out/skeleton/.
skeleton:
	mkdir -p out/skeleton
	sudo docker run --rm --network monitor_sandbox --network monitor_egress \
		--env-file .env \
		-v "$(CURDIR)":/src:ro -w /src \
		-v "$(CURDIR)/out":/src/out \
		-v "$(shell go env GOMODCACHE)":/go/pkg/mod:ro \
		-e GOPROXY=off -e GOTOOLCHAIN=local \
		golang:1.27 go run ./cmd/skeleton $(ARGS)

# The live acceptance test, which costs about $0.30: real explorations of two firewalla.com products. It needs the
# production stack (make up), not the test override, because it reaches the real site through the real proxy. Only
# ANTHROPIC_API_KEY goes from .env into the container. Two explorations can take longer than go test's default 10 min.
acceptance:
	@grep -q '^ANTHROPIC_API_KEY=.' .env || { echo "Set ANTHROPIC_API_KEY in .env."; exit 1; }
	ANTHROPIC_API_KEY="$$(sed -n 's/^ANTHROPIC_API_KEY=//p' .env)" \
	sudo --preserve-env=ANTHROPIC_API_KEY docker run --rm --network monitor_sandbox --network monitor_egress \
		-e ANTHROPIC_API_KEY \
		-v "$(CURDIR)":/src:ro -w /src \
		-v "$(shell go env GOMODCACHE)":/go/pkg/mod:ro \
		-e GOPROXY=off -e GOTOOLCHAIN=local -e GOFLAGS=-p=1 \
		golang:1.27 go test -tags live -run TestLiveAcceptance -v -count=1 -timeout 25m ./internal/acceptance/

# The release this checkout is, as git describe names it, such as v0.2.3 or v0.2.3-4-gabc1234. The app shows it in
# Settings and compares it with the newest release.
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
VERSION_LDFLAGS = -ldflags "-X changedetection/internal/release.Version=$(VERSION)"

# Compose looks for .env next to compose.yaml, so name the root one for PORT and PROXY_DENY_CIDRS.
up:
	VERSION=$(VERSION) docker compose --env-file .env -f deploy/compose.yaml up -d --build

down:
	docker compose --env-file .env -f deploy/compose.yaml down

# The release archive for an LXC, for one architecture: out/website-monitor_linux_$(ARCH).tar.gz. It holds the app, the
# proxy and deploy/lxc's files, with install.sh at the top. The release workflow builds it for amd64 and arm64.
ARCH ?= amd64
LXC_DIR = out/lxc/$(ARCH)/website-monitor
.PHONY: lxc-release
lxc-release:
	rm -rf $(LXC_DIR) && mkdir -p $(LXC_DIR)/bin
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath $(VERSION_LDFLAGS) -o $(LXC_DIR)/bin/website-monitor \
		./cmd/app
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -o $(LXC_DIR)/bin/website-monitor-proxy ./cmd/proxy
	cp -R deploy/lxc/. $(LXC_DIR)/
	cp deploy/browser/policies.json $(LXC_DIR)/chromium-policies.json
	echo $(VERSION) > $(LXC_DIR)/VERSION
	tar -czf out/website-monitor_linux_$(ARCH).tar.gz -C out/lxc/$(ARCH) website-monitor

# The documentation website in site/. site-dev serves it at http://localhost:4321/changedetection.ai/ and reloads it as
# you edit a page; site-build writes it to site/dist, as the docs workflow does. Astro needs Node 22.23.4 or newer, and
# its anonymous telemetry stays off.
.PHONY: site-dev site-build
SITE_ENV = ASTRO_TELEMETRY_DISABLED=1

site/node_modules: site/package.json site/package-lock.json
	npm --prefix site ci --no-fund --no-audit
	touch $@

site-dev: site/node_modules
	cd site && $(SITE_ENV) npm run dev

site-build: site/node_modules
	cd site && $(SITE_ENV) npm run build

# Quality checks. make tools installs the pinned linters and scanners into bin/ (see scripts/install-tools.sh), syncs
# Vale's pinned packages (see .vale.ini), builds the Go tools pinned in tools/go.mod, and installs the e2e project's npm
# packages, which include the TypeScript and Markdown linters. make check then runs every check that needs no network;
# make check-all adds make vuln, which downloads vulnerability databases.
.PHONY: tools hooks fmt lint lint-changed lint-docker lint-shell lint-ts lint-docs lint-prose lint-compose gen-check secrets \
	vuln test-race check check-all

# go tool with the tools module, so govulncheck's and shfmt's dependencies stay out of the app's go.mod.
GO_TOOLS = go tool -modfile=tools/go.mod
# Tracked and new files that .gitignore doesn't ignore.
SHELL_SCRIPTS = $(shell git ls-files -co --exclude-standard '*.sh')
DOCKERFILES = $(shell git ls-files -co --exclude-standard '*Dockerfile')
# .vale.ini's IgnoredPaths leaves out the generated and vendored ones.
PROSE_FILES = $(shell git ls-files -co --exclude-standard '*.md' '*.go')
SHFMT_FLAGS = -s -i 2 -ci -bn

tools:
	scripts/install-tools.sh
	bin/vale sync
	$(GO_TOOLS) govulncheck -version >/dev/null
	$(GO_TOOLS) shfmt --version >/dev/null
	cd e2e && npm ci --no-audit --no-fund

# Installs the git hooks in lefthook.yml: pre-commit checks on the staged files, and the commit message check.
hooks:
	bin/lefthook install

fmt:
	bin/golangci-lint fmt
	go tool templ fmt .
	$(GO_TOOLS) shfmt -w $(SHFMT_FLAGS) $(SHELL_SCRIPTS)

lint:
	bin/golangci-lint run ./...

# Only the files changed since the last commit, for a quick check while working.
lint-changed:
	bin/golangci-lint run --new-from-rev=HEAD --whole-files ./...

lint-docker:
	bin/hadolint $(DOCKERFILES)

lint-shell:
	bin/shellcheck -o all -S style -x $(SHELL_SCRIPTS)
	$(GO_TOOLS) shfmt -d $(SHFMT_FLAGS) $(SHELL_SCRIPTS)

lint-ts:
	cd e2e && node_modules/.bin/tsc --noEmit && node_modules/.bin/eslint .

# Each dark diagram is its light one with other colors, so lint-docs checks that nothing else differs.
lint-docs:
	e2e/node_modules/.bin/markdownlint-cli2
	bin/typos
	@for dark in site/src/assets/*-dark.svg; do \
		light=$${dark%-dark.svg}-light.svg; \
		test "$$(sed '/<style>/,/<\/style>/d;/lint-docs checks that/d' "$$light")" = \
			"$$(sed '/<style>/,/<\/style>/d;/lint-docs checks that/d' "$$dark")" \
			|| { echo "$$dark must match $$light except for its <style> block."; exit 1; }; \
	done

# Plain English in the docs and the Go comments, by the rules in .vale.ini. Errors fail the check; warnings only print.
# --no-global keeps a personal Vale config out of it.
lint-prose:
	bin/vale test .vale/styles/STE
	bin/vale --no-global $(PROSE_FILES)

# Every combination of Compose files that the targets above and the docs use. Compose reads compose.yaml's env_file,
# the root .env that holds the API key, even just to validate. Run from a temporary project directory, it finds empty
# stand-ins there instead, so this never reads the real .env and works without one.
COMPOSE_CONFIG = docker compose --project-directory "$$tmp/deploy" -f deploy/compose.yaml
lint-compose:
	@tmp=$$(mktemp -d) && trap 'rm -rf "$$tmp"' EXIT && \
	mkdir -p "$$tmp/deploy" "$$tmp/e2e" && touch "$$tmp/.env" "$$tmp/e2e/e2e.env" && \
	$(COMPOSE_CONFIG) config -q && \
	$(COMPOSE_CONFIG) -f deploy/compose.test.yaml config -q && \
	$(COMPOSE_CONFIG) -f deploy/compose.test.yaml -f deploy/compose.e2e.yaml config -q && \
	$(COMPOSE_CONFIG) -f deploy/compose.gvisor.yaml config -q

# Generated code must match its sources, and both modules must be tidy and match their go.sum. Run tools/go.mod's
# checks from inside tools/: with -modfile from here, Go would count the app's packages as part of that module.
gen-check:
	go tool sqlc diff
	go tool sqlc vet
	go tool templ generate
	git diff --exit-code -- '*_templ.go'
	go mod tidy -diff
	go mod verify
	go -C tools mod tidy -diff
	go -C tools mod verify

# Secrets in the files git would commit (tracked, or new and not ignored, so never .env) and in every commit.
secrets:
	git ls-files -z -co --exclude-standard | xargs -0 bin/betterleaks dir -c .betterleaks.toml --redact --no-banner
	bin/betterleaks git -c .betterleaks.toml --redact --no-banner .

# Known vulnerabilities in the Go code and its modules, the e2e npm packages, and the images make up builds. grype
# fails on a High or Critical vulnerability that has a fix, which a rebuild or an upgrade can pick up. Its database
# takes about 3.5 GB in the user's cache directory (schema v6, December 2026), an update briefly holds a second copy,
# and each image is saved to a temporary file of up to about 1.2 GB while it's scanned.
VULN_IMAGES = monitor-app monitor-proxy monitor-browser
vuln:
	$(GO_TOOLS) govulncheck ./...
	bin/osv-scanner scan source --lockfile=e2e/package-lock.json
	@free_kb=$$(df -Pk "$$HOME" | awk 'NR == 2 {print $$4}'); \
	if [ "$$free_kb" -lt 5000000 ]; then \
		echo "grype needs about 5 GB free under $$HOME, for its database and an image; $$((free_kb / 1024)) MB is free."; \
		exit 1; \
	fi
	bin/grype db update
	@tmp=$$(mktemp -d) && trap 'rm -rf "$$tmp"' EXIT && \
	for image in $(VULN_IMAGES); do \
		echo "== $$image"; \
		sudo docker save "$$image" > "$$tmp/image.tar" && \
		bin/grype --only-fixed --fail-on high "docker-archive:$$tmp/image.tar" || exit 1; \
	done

test-race:
	CGO_ENABLED=1 go test -race -shuffle=on ./...

check: lint lint-docker lint-shell lint-ts lint-docs lint-prose lint-compose gen-check secrets test-race

check-all: check vuln
