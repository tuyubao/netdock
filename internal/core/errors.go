package core

import (
	"errors"
	"fmt"
)

// The error classes below are the normalized vocabulary every core adapter
// uses. Callers classify an error with errors.Is instead of matching on the
// message of a core specific error.
var (
	// ErrUnsupported marks an operation the core does not implement.
	ErrUnsupported = errors.New("core: operation not supported")
	// ErrNotFound marks a missing resource.
	ErrNotFound = errors.New("core: resource not found")
	// ErrAlreadyExists marks a resource that already exists.
	ErrAlreadyExists = errors.New("core: resource already exists")
	// ErrPermissionDenied marks a rejected operation.
	ErrPermissionDenied = errors.New("core: permission denied")
	// ErrUnavailable marks a core that cannot be reached or that refused
	// to serve the request.
	ErrUnavailable = errors.New("core: unavailable")
	// ErrDeadlineExceeded marks a call that ran out of time.
	ErrDeadlineExceeded = errors.New("core: deadline exceeded")
	// ErrVersionMismatch marks a core whose version is not allowed.
	ErrVersionMismatch = errors.New("core: version mismatch")
	// ErrInvalidArgument marks a request the core rejected as malformed.
	ErrInvalidArgument = errors.New("core: invalid argument")
	// ErrIncompleteRuntimeView marks a runtime view that is not
	// authoritative. Such a view must never be treated as an empty set.
	ErrIncompleteRuntimeView = errors.New("core: incomplete runtime view")
	// ErrDegraded marks a node whose latest deployment ended DEGRADED: the
	// configuration the core will load is unknown or the rollback failed.
	// New publishes and desired-state mutations are refused until an
	// operator resolves the node manually; read-only diagnostics remain
	// available.
	ErrDegraded = errors.New("core: node is degraded")
	// ErrAbnormalResponse marks a response that does not follow the
	// protocol. It is raised instead of silently dropping data.
	ErrAbnormalResponse = errors.New("core: abnormal response")
	// ErrNotImplemented marks an operation that is not implemented yet.
	ErrNotImplemented = errors.New("core: not implemented")
	// ErrInternal marks an unexpected internal failure that is neither the
	// caller's fault nor a classification of a remote outcome.
	ErrInternal = errors.New("core: internal error")
)

// Error is the error type every core adapter returns. It carries a
// normalized class, the operation that failed and a short detail.
//
// The detail never contains credentials or raw protobuf payloads.
type Error struct {
	// Class is the normalized class of the failure.
	Class error
	// Op names the operation that failed.
	Op string
	// Detail describes the failure.
	Detail string
}

// Error implements the error interface.
func (e *Error) Error() string {
	switch {
	case e == nil:
		return "<nil>"
	case e.Op == "" && e.Detail == "":
		return e.Class.Error()
	case e.Op == "":
		return fmt.Sprintf("%s: %s", e.Class, e.Detail)
	case e.Detail == "":
		return fmt.Sprintf("%s: %s", e.Class, e.Op)
	default:
		return fmt.Sprintf("%s: %s: %s", e.Class, e.Op, e.Detail)
	}
}

// Unwrap exposes the class so that errors.Is works against the sentinels.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Class
}

// NewError builds an Error with the given class.
func NewError(class error, op, detail string) *Error {
	return &Error{Class: class, Op: op, Detail: detail}
}

// NewErrorf builds an Error with a formatted detail. The format arguments
// must never be a credential.
func NewErrorf(class error, op, format string, args ...any) *Error {
	return &Error{Class: class, Op: op, Detail: fmt.Sprintf(format, args...)}
}

// ClassOf returns the normalized class of err, or nil when err does not
// belong to the core error vocabulary.
func ClassOf(err error) error {
	if err == nil {
		return nil
	}
	var coreErr *Error
	if errors.As(err, &coreErr) {
		return coreErr.Class
	}
	return nil
}
