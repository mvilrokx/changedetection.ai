# Built with the repo root as the context: docker build -f deploy/app/Dockerfile .
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/app ./cmd/app
COPY internal ./internal
COPY web ./web
RUN CGO_ENABLED=0 go build -trimpath -o /app ./cmd/app
# Distroless has no shell to create it with. A new named volume takes this directory's owner, so the nonroot user can
# write the database there.
RUN mkdir /data

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /app /app
COPY --from=build --chown=65532:65532 /data /data
EXPOSE 9999
ENTRYPOINT ["/app"]
