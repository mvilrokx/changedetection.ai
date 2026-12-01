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

# Compose looks for .env next to compose.yaml, so name the root one for PORT and PROXY_DENY_CIDRS.
up:
	docker compose --env-file .env -f deploy/compose.yaml up -d --build

down:
	docker compose --env-file .env -f deploy/compose.yaml down
