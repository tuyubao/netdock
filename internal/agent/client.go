package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"netdock/internal/agentproto"
)

// ControlError is the stable Agent-side Control error.
type ControlError struct {
	Status  int
	Code    string
	Message string
}

func (e *ControlError) Error() string {
	return fmt.Sprintf("agent: control returned %d %s", e.Status, e.Code)
}

// Client is the outbound-only, mTLS Control client.
type Client struct {
	baseURL string
	http    *http.Client
}

// NewClient loads the local client identity and returns a polling client.
func NewClient(cfg Config) (*Client, error) {
	certificate, _, err := LoadIdentity(cfg)
	if err != nil {
		return nil, err
	}
	client, err := newHTTPClient(cfg, []tls.Certificate{certificate})
	if err != nil {
		return nil, err
	}
	return &Client{baseURL: cfg.ControlURL, http: client}, nil
}

// NewEnrollmentClient returns a server-authenticated client without a client
// certificate.
func NewEnrollmentClient(cfg Config) (*http.Client, error) {
	return enrollHTTPClient(cfg)
}

func newHTTPClient(cfg Config, certificates []tls.Certificate) (*http.Client, error) {
	roots, err := controlRoots(cfg)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSClientConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			RootCAs:      roots,
			Certificates: certificates,
		},
		ForceAttemptHTTP2: true,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   35 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return fmt.Errorf("agent: control redirects are not allowed")
		},
	}, nil
}

func enrollHTTPClient(cfg Config) (*http.Client, error) {
	return newHTTPClient(cfg, nil)
}

func controlRoots(cfg Config) (*x509.CertPool, error) {
	if strings.TrimSpace(cfg.ControlCAFile) == "" {
		// nil uses the system trust store. There is deliberately no
		// InsecureSkipVerify option.
		return nil, nil
	}
	pemBytes, err := os.ReadFile(cfg.ControlCAFile)
	if err != nil {
		return nil, fmt.Errorf("agent: read control CA file: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("agent: control CA file contains no certificate")
	}
	return pool, nil
}

// Poll submits heartbeat/capabilities/last result and claims at most one
// command.
func (c *Client) Poll(ctx context.Context, request agentproto.PollRequest) (*agentproto.PollResponse, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("agent: encode poll: %w", err)
	}
	response, payload, err := postJSON(ctx, c.http, c.baseURL+"/agent/v1/poll", body, "")
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, controlError(response.StatusCode, payload)
	}
	var parsed agentproto.PollResponse
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return nil, fmt.Errorf("agent: decode poll response: %w", err)
	}
	return &parsed, nil
}

// UploadTraffic uploads bounded traffic batches.
func (c *Client) UploadTraffic(ctx context.Context, request agentproto.TrafficUploadRequest) (*agentproto.TrafficUploadResponse, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("agent: encode traffic: %w", err)
	}
	if len(body) > agentproto.MaxTrafficBatchBytes {
		return nil, fmt.Errorf("agent: traffic upload exceeds the size limit")
	}
	response, payload, err := postJSON(ctx, c.http, c.baseURL+"/agent/v1/traffic", body, "")
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, controlError(response.StatusCode, payload)
	}
	var parsed agentproto.TrafficUploadResponse
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return nil, fmt.Errorf("agent: decode traffic response: %w", err)
	}
	return &parsed, nil
}

// Renew rotates the client certificate over the current mTLS channel.
func (c *Client) Renew(ctx context.Context, csr string) (*agentproto.CertificateBundle, error) {
	body, err := json.Marshal(agentproto.RenewRequest{CSR: csr})
	if err != nil {
		return nil, err
	}
	response, payload, err := postJSON(ctx, c.http, c.baseURL+"/agent/v1/renew", body, "")
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, controlError(response.StatusCode, payload)
	}
	var bundle agentproto.CertificateBundle
	if err := json.Unmarshal(payload, &bundle); err != nil {
		return nil, fmt.Errorf("agent: decode renewal response: %w", err)
	}
	return &bundle, nil
}

func postJSON(ctx context.Context, client *http.Client, target string, body []byte, contentType string) (*http.Response, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("agent: build control request: %w", err)
	}
	if contentType == "" {
		contentType = "application/json"
	}
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("User-Agent", "NetDock-Agent/1")
	response, err := client.Do(request)
	if err != nil {
		return nil, nil, fmt.Errorf("agent: control request failed: %w", err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, maxControlResponseBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("agent: read control response: %w", err)
	}
	if len(payload) > maxControlResponseBytes {
		return nil, nil, fmt.Errorf("agent: control response exceeds the size limit")
	}
	return response, payload, nil
}

func controlError(status int, body []byte) error {
	var envelope agentproto.ErrorEnvelope
	if err := json.Unmarshal(body, &envelope); err == nil && envelope.Error.Code != "" {
		return &ControlError{Status: status, Code: envelope.Error.Code, Message: envelope.Error.Message}
	}
	return &ControlError{Status: status, Code: "CONTROL_ERROR", Message: "the control request failed"}
}
