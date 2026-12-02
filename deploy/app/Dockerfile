# Built with the repo root as the context: docker build -f deploy/app/Dockerfile .
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/app ./cmd/app
COPY internal ./internal
COPY web ./web
# Distroless has no shell to create /data with, so it's made here. A new named volume takes that directory's owner, so
# the nonroot user can write the database there.
# The release, from make up. The app shows it in Settings and compares it with the newest release.
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-X changedetection/internal/release.Version=${VERSION}" -o /app ./cmd/app \
 && mkdir /data

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /app /app
COPY --from=build --chown=65532:65532 /data /data
EXPOSE 9999
ENTRYPOINT ["/app"]
