# One image holds every Go binary (api, worker, sentinelctl, target); the
# compose file picks the entrypoint per service. The final stage is distroless:
# no shell, no package manager, runs as an unprivileged user.
ARG GO_VERSION=1.27

FROM golang:${GO_VERSION}-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ENV CGO_ENABLED=0 GOOS=linux
RUN mkdir -p /out && \
    go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api && \
    go build -trimpath -ldflags="-s -w" -o /out/worker ./cmd/worker && \
    go build -trimpath -ldflags="-s -w" -o /out/sentinelctl ./cmd/sentinelctl && \
    go build -trimpath -ldflags="-s -w" -o /out/target ./cmd/target

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/ /usr/local/bin/
USER nonroot:nonroot
ENV TZ=UTC
ENTRYPOINT ["/usr/local/bin/api"]
