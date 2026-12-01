# Built with the repo root as the context: docker build -f deploy/proxy/Dockerfile .
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/proxy ./cmd/proxy
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -o /proxy ./cmd/proxy

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /proxy /proxy
EXPOSE 3128
ENTRYPOINT ["/proxy"]
