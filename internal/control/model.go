// Package control owns node identities, the dedicated Agent CA, one-time
// enrollment, certificate lifecycle and the control-side command queue. It
// never stores an Agent private key or inbound TLS material.
package control

import (
	"errors"
	"time"
)

// Node is the control-side node metadata.
type Node struct {
	ID                 string
	Name               string
	CoreType           string
	AdvertisedHost     string
	DesiredGeneration  int64
	ObservedGeneration int64
	Status             string
	AgentManaged       bool
	AgentStatus        string
	AgentVersion       string
	CapabilitiesJSON   string
	LastSeenAtMs       *int64
	CreatedAtMs        int64
	UpdatedAtMs        int64
}

// EnrollmentToken is the redacted enrollment metadata.
type EnrollmentToken struct {
	ID          string
	NodeID      string
	Label       string
	CreatedAtMs int64
	ExpiresAtMs int64
	UsedAtMs    *int64
	RevokedAtMs *int64
}

// Certificate is the redacted client certificate metadata.
type Certificate struct {
	ID           string
	NodeID       string
	Serial       string
	SubjectURI   string
	NotBeforeMs  int64
	NotAfterMs   int64
	IssuedAtMs   int64
	RevokedAtMs  *int64
	RevokeReason string
	SupersededBy string
}

// AgentIdentity is the authenticated peer identity of a command request.
type AgentIdentity struct {
	NodeID     string
	Serial     string
	NotAfterMs int64
}

// CertificateBundle is returned once by enrollment/renewal.
type CertificateBundle struct {
	CertificatePEM string
	CAPEM          string
	Serial         string
	NotAfterMs     int64
	NodeID         string
}

// Error classes.
var (
	// ErrNodeNotFound marks a missing node.
	ErrNodeNotFound = errors.New("control: node does not exist")
	// ErrNodeExists marks a duplicate node name.
	ErrNodeExists = errors.New("control: node already exists")
	// ErrNodeInUse marks a delete refused by foreign keys.
	ErrNodeInUse = errors.New("control: node still owns resources")
	// ErrEnrollmentNotFound marks an unknown/used/expired/revoked token.
	ErrEnrollmentNotFound = errors.New("control: enrollment token is not available")
	// ErrInvalidCSR marks an invalid or improperly bound CSR.
	ErrInvalidCSR = errors.New("control: certificate request is invalid")
	// ErrAgentUnauthorized marks a client certificate that is not an active
	// node identity.
	ErrAgentUnauthorized = errors.New("control: agent identity is not authorized")
	// ErrCertificateNotFound marks a missing certificate serial.
	ErrCertificateNotFound = errors.New("control: certificate does not exist")
)

// DefaultEnrollmentTTL bounds an unused enrollment token.
const DefaultEnrollmentTTL = time.Hour

// MaxEnrollmentTTL bounds an enrollment token lifetime.
const MaxEnrollmentTTL = 24 * time.Hour

// DefaultAgentCertTTL is the client certificate lifetime.
const DefaultAgentCertTTL = 24 * time.Hour
