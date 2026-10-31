// Package e2etrojan is a minimal real Trojan+TLS client for the isolated
// Task 14A checks. It performs a real TLS handshake and the Trojan CONNECT
// handshake; it never disables certificate verification.
package e2etrojan

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// Dial connects to the Trojan server and requests a tunnel to target
// (host:port). roots must explicitly trust the test certificate.
func Dial(ctx context.Context, serverAddr, serverName, password, target string, roots *x509.CertPool) (net.Conn, error) {
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 5 * time.Second},
		Config: &tls.Config{
			ServerName: serverName,
			RootCAs:    roots,
			MinVersion: tls.VersionTLS12,
		},
	}
	conn, err := dialer.DialContext(ctx, "tcp", serverAddr)
	if err != nil {
		return nil, fmt.Errorf("tls: %w", err)
	}
	hash := sha256.Sum224([]byte(password))
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		_ = conn.Close()
		return nil, fmt.Errorf("invalid target port")
	}
	var request strings.Builder
	request.WriteString(hex.EncodeToString(hash[:]))
	request.WriteString("\r\n")
	request.WriteByte(0x01) // CONNECT; the address follows immediately.
	ip := net.ParseIP(host)
	if ip4 := ip.To4(); ip4 != nil {
		request.WriteByte(0x01)
		request.Write(ip4)
	} else if ip != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("IPv6 targets are not supported by the test client")
	} else {
		if len(host) > 255 {
			_ = conn.Close()
			return nil, fmt.Errorf("target host too long")
		}
		request.WriteByte(0x03)
		request.WriteByte(byte(len(host)))
		request.WriteString(host)
	}
	request.WriteByte(byte(port >> 8))
	request.WriteByte(byte(port))
	request.WriteString("\r\n")
	if _, err := conn.Write([]byte(request.String())); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("trojan handshake: %w", err)
	}
	return conn, nil
}
