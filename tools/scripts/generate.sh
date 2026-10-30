#!/usr/bin/env bash
#
# Regenerate internal/xraypb from the official Xray-core .proto sources.
#
# The pipeline is reproducible and offline-verifiable:
#
#   1. the upstream Xray-core module archive for the pinned commit is fetched
#      from the local module cache or a Go module proxy, and verified against
#      the signed `h1:` hash published by sum.golang.org;
#   2. every .proto file is verified against the SHA-256 recorded in
#      internal/xraypb/manifest.json;
#   3. the .proto files are compiled with the pure-Go bufbuild/protocompile
#      compiler and handed to protoc-gen-go and protoc-gen-go-grpc;
#   4. every generated file is verified against the SHA-256 recorded in the
#      same manifest, so a drifted generator or a modified upstream file is
#      rejected instead of silently committed.
#
# Usage: tools/scripts/generate.sh [--update]
#
#   --update  rewrite the "generated" section of the manifest with the hashes
#             of the files produced by this run (use only when the generated
#             code is expected to change).

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TOOLS_DIR="$REPO_ROOT/tools"
OUT_DIR="$REPO_ROOT/internal/xraypb"
MANIFEST="$OUT_DIR/manifest.json"
GO_PREFIX="netdock/internal/xraypb"
PATH_PREFIX="internal/xraypb"

MODE="verify"
if [[ "${1:-}" == "--update" ]]; then
	MODE="update"
fi

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT

BIN_DIR="$WORK_DIR/bin"
mkdir -p "$BIN_DIR"

echo "==> building generators"
(
	cd "$TOOLS_DIR"
	GOFLAGS=-mod=mod go build -o "$BIN_DIR/protogen" ./protogen
	GOFLAGS=-mod=mod go build -o "$BIN_DIR/upstream" ./upstream
	GOFLAGS=-mod=mod go build -o "$BIN_DIR/manifest" ./manifest
	GOFLAGS=-mod=mod go build -o "$BIN_DIR/descsum" ./descsum
	GOFLAGS=-mod=mod go build -o "$BIN_DIR/protoc-gen-go" google.golang.org/protobuf/cmd/protoc-gen-go
	GOFLAGS=-mod=mod go build -o "$BIN_DIR/protoc-gen-go-grpc" google.golang.org/grpc/cmd/protoc-gen-go-grpc
)

echo "==> fetching upstream proto sources"
"$BIN_DIR/upstream" -manifest "$MANIFEST" -out "$WORK_DIR/protos"

PLUGIN_ARGS=()
while IFS= read -r proto_file; do
	PLUGIN_ARGS+=(-file "$proto_file")
done < <("$BIN_DIR/upstream" -manifest "$MANIFEST" -list)

echo "==> checking the upstream descriptors against the manifest"
"$BIN_DIR/descsum" -root "$WORK_DIR/protos" "${PLUGIN_ARGS[@]}" -verify "$MANIFEST"

echo "==> generating stubs"
"$BIN_DIR/protogen" \
	-root "$WORK_DIR/protos" \
	-out "$WORK_DIR/out" \
	-prefix "$GO_PREFIX" \
	-plugin "$BIN_DIR/protoc-gen-go" \
	-plugin "$BIN_DIR/protoc-gen-go-grpc" \
	"${PLUGIN_ARGS[@]}"

echo "==> checking generated files against the manifest"
"$BIN_DIR/manifest" -file "$MANIFEST" -mode "$MODE" -dir "$WORK_DIR/out" -prefix "$PATH_PREFIX"

echo "==> syncing generated files into $OUT_DIR"
for dir in app common core proxy transport; do
	rm -rf "${OUT_DIR:?}/${dir}"
done
cp -R "$WORK_DIR/out/." "$OUT_DIR/"

echo "==> writing $OUT_DIR/MANIFEST.md"
"$BIN_DIR/manifest" -file "$MANIFEST" -mode markdown >"$OUT_DIR/MANIFEST.md"

echo "==> done"
