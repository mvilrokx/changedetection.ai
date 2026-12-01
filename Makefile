.PHONY: generate test test-integration skeleton up down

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
		golang:1.26 go test -p 1 -tags integration ./...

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
		golang:1.26 go run ./cmd/skeleton $(ARGS)

# Compose looks for .env next to compose.yaml, so name the root one for PORT and PROXY_DENY_CIDRS.
up:
	docker compose --env-file .env -f deploy/compose.yaml up -d --build

down:
	docker compose --env-file .env -f deploy/compose.yaml down
