# Build from the repository root:
#   docker build -f deploy/Dockerfile -t cloudflare-ddns .

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY *.go ./
COPY internal ./internal

ARG TARGETOS TARGETARCH VERSION=docker
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /cloudflare-ddns .

FROM scratch

COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /cloudflare-ddns /cloudflare-ddns

USER 65534:65534

ENTRYPOINT ["/cloudflare-ddns"]
CMD ["run", "-config", "/config.toml"]
