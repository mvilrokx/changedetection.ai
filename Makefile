.PHONY: generate test test-integration up

generate:
	go tool sqlc generate
	go tool templ generate

test:
	go test ./...

# The host has no route into the sandbox network, so these run in a container on it, with modules from the host's cache.
test-integration:
	sudo docker run --rm --network monitor_sandbox \
		-v "$(CURDIR)":/src -w /src \
		-v "$(shell go env GOMODCACHE)":/go/pkg/mod:ro \
		-e GOPROXY=off -e GOTOOLCHAIN=local \
		golang:1.26 go test -tags integration ./...

up:
	docker compose -f deploy/compose.yaml up --build
