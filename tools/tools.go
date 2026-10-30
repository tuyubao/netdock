//go:build tools

// Package tools pins the protoc plugins that scripts/generate.sh builds. The
// build tag keeps them out of ordinary builds; `go mod tidy` still records
// them, so the generator versions cannot drift.
package tools

import (
	_ "google.golang.org/grpc/cmd/protoc-gen-go-grpc"
	_ "google.golang.org/protobuf/cmd/protoc-gen-go"
)
