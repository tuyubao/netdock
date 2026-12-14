# syntax=docker/dockerfile:1

FROM node:22-bookworm-slim AS web-build
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.22.10-bookworm AS backend-build
ENV GOMAXPROCS=2 GOMEMLIMIT=192MiB
WORKDIR /src
COPY --from=web-build /src/web/dist/ /out/html/
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY migrations/ ./migrations/
RUN CGO_ENABLED=1 go build -p 1 -trimpath -ldflags="-s -w" -o /out/netdock ./cmd/netdock

FROM debian:bookworm-slim AS backend
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl gosu jq nginx-light openssl \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --system --gid 10001 netdock \
    && useradd --system --uid 10001 --gid netdock --home-dir /var/lib/netdock netdock
COPY --from=backend-build /out/netdock /usr/local/bin/netdock
COPY --from=backend-build /out/html/ /usr/share/netdock/html/
COPY deploy/docker/netdock-entrypoint.sh /usr/local/bin/netdock-entrypoint
COPY deploy/docker/nginx.conf /etc/netdock/nginx.conf
RUN chmod 0755 /usr/local/bin/netdock /usr/local/bin/netdock-entrypoint \
    && install -d -m 0700 -o netdock -g netdock /var/lib/netdock \
    && install -d -m 0755 -o netdock -g netdock /var/lib/nginx
EXPOSE 8088 9443
ENTRYPOINT ["/usr/local/bin/netdock-entrypoint"]
CMD ["netdock", "control", "--config", "/var/lib/netdock/config.json"]
