.PHONY: generate test test-integration up

generate:
	go tool sqlc generate
	go tool templ generate

test:
	go test ./...

test-integration:
	go test -tags integration ./...

up:
	docker compose -f deploy/compose.yaml up --build
