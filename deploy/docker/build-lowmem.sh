#!/bin/sh
# Reuse an existing NetDock runtime on a Linux host with compatible glibc.
# Only copy release artifacts into the build context.
set -eu
cd "$(dirname "$0")/../.."
docker image inspect netdock:local >/dev/null
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
export GOMAXPROCS=2 GOMEMLIMIT=192MiB
CGO_ENABLED=1 go build -p 1 -ldflags="-s -w" -o "$stage/netdock" ./cmd/netdock
(
  cd web
  if [ ! -x node_modules/.bin/vite ]; then npm ci; fi
  npm run build
)
cp -R web/dist "$stage/html"
cp deploy/docker/nginx.conf deploy/docker/netdock-entrypoint.sh "$stage/"
docker build -t netdock:release -f - "$stage" <<'DOCKER'
FROM netdock:local
RUN rm -rf /usr/share/netdock/html
COPY netdock /usr/local/bin/netdock
COPY html/ /usr/share/netdock/html/
COPY nginx.conf /etc/netdock/nginx.conf
COPY netdock-entrypoint.sh /usr/local/bin/netdock-entrypoint
RUN chmod 0755 /usr/local/bin/netdock /usr/local/bin/netdock-entrypoint && nginx -t -c /etc/netdock/nginx.conf && ldd /usr/local/bin/netdock > /tmp/linked-libs && ! grep -q "not found" /tmp/linked-libs
DOCKER
