package health

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"time"
)

// DefaultCanaryTimeout bounds one protocol canary connection.
const DefaultCanaryTimeout = 3 * time.Second

// TLSCanary completes a TLS handshake against each expected listener. A
// successful handshake proves the listener terminates TLS and is reachable;
// it does not authenticate a proxy credential, so it must not be described
// as a credential level check.
type TLSCanary struct {
	// Timeout bounds one connection.
	Timeout time.Duration
	// ServerName is the TLS SNI to request.
	ServerName string
	// RootCAs optionally overrides the trust store; tests inject one.
	RootCAs *x509.CertPool
}

// NewTLSCanary returns a TLS canary.
func NewTLSCanary(timeout time.Duration, serverName string, rootCAs *x509.CertPool) *TLSCanary {
	if timeout <= 0 {
		timeout = DefaultCanaryTimeout
	}
	return &TLSCanary{Timeout: timeout, ServerName: serverName, RootCAs: rootCAs}
}

// Check runs the handshake against every expected listener.
func (c *TLSCanary) Check(ctx context.Context, expectations []ListenerExpectation) error {
	for _, expected := range expectations {
		address := dialableAddress(expected.Address)
		dialer := &net.Dialer{Timeout: c.Timeout}
		conn, err := tls.DialWithDialer(dialer, "tcp", net.JoinHostPort(address, fmt.Sprint(expected.Port)), &tls.Config{
			ServerName: c.ServerName,
			RootCAs:    c.RootCAs,
			MinVersion: tls.VersionTLS12,
		})
		if err != nil {
			return fmt.Errorf("listener %s:%d: %w", expected.Address, expected.Port, err)
		}
		_ = conn.Close()
	}
	return nil
}

// dialableAddress maps a wildcard bind address to loopback.
func dialableAddress(address string) string {
	switch address {
	case "", "0.0.0.0":
		return "127.0.0.1"
	case "::":
		return "::1"
	default:
		return address
	}
}
