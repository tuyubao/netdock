package health

import (
	"context"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func TestTLSCanaryCompletesAHandshake(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	host, portText, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		t.Fatalf("split server address: %v", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())

	canary := NewTLSCanary(time.Second, "example.com", pool)
	if err := canary.Check(context.Background(), []ListenerExpectation{{Address: host, Port: uint32(port)}}); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

func TestTLSCanaryFailsOnAnUntrustedServer(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	parsed, _ := url.Parse(server.URL)
	host, portText, _ := net.SplitHostPort(parsed.Host)
	port, _ := strconv.Atoi(portText)

	// The default trust store does not know the test certificate.
	canary := NewTLSCanary(time.Second, "example.com", x509.NewCertPool())
	if err := canary.Check(context.Background(), []ListenerExpectation{{Address: host, Port: uint32(port)}}); err == nil {
		t.Fatal("Check succeeded against an untrusted certificate")
	}
}
