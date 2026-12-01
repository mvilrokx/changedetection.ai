# Only the e2e stack builds this (deploy/compose.e2e.yaml), with the repo root as the context.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY e2e/fakeclaude ./e2e/fakeclaude
RUN CGO_ENABLED=0 go build -trimpath -o /fakeclaude ./e2e/fakeclaude

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /fakeclaude /fakeclaude
EXPOSE 8080
ENTRYPOINT ["/fakeclaude"]
