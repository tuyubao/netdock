package monitoring

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"crypto/tls"

	"github.com/oklog/ulid/v2"

	"netdock/internal/core"
)

const (
	maxDeliveryAttempts = 3
	deliveryTimeout     = 5 * time.Second
	maxWebhookBodyRead  = 4096
)

// DeliveryQueue persists outbound webhook deliveries so a process restart
// does not silently drop a notification.
type DeliveryQueue struct {
	db *sql.DB
}

// NewDeliveryQueue returns a queue.
func NewDeliveryQueue(db *sql.DB) *DeliveryQueue { return &DeliveryQueue{db: db} }

// Enqueue records one delivery attempt.
func (q *DeliveryQueue) Enqueue(ctx context.Context, event Event, transition Transition, now time.Time) error {
	const op = "monitoring.DeliveryQueue.Enqueue"
	nowMs := now.UnixMilli()
	_, err := q.db.ExecContext(ctx, `
		INSERT INTO monitor_deliveries
			(id, event_id, webhook_id, transition, state, attempts, next_attempt_at_ms,
			 created_at_ms, updated_at_ms)
		VALUES (?, ?, 'default', ?, 'PENDING', 0, ?, ?, ?)`,
		ulid.Make().String(), event.ID, string(transition), nowMs, nowMs, nowMs)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "insert delivery: %v", err)
	}
	return nil
}

// WebhookSender delivers one signed payload. Tests inject a fake.
type WebhookSender interface {
	Send(ctx context.Context, target string, secret []byte, body []byte) error
}

// DeliveryError classifies a failure as permanent or retryable.
type DeliveryError struct {
	Cause     error
	Code      string
	Permanent bool
}

func (e *DeliveryError) Error() string {
	if e.Cause == nil {
		return e.Code
	}
	return e.Code + ": " + e.Cause.Error()
}

func (e *DeliveryError) Unwrap() error { return e.Cause }

// DeliveryWorker drains the persisted queue with bounded retries.
type DeliveryWorker struct {
	db       *sql.DB
	webhooks *WebhookStore
	sender   WebhookSender
	logger   *slog.Logger
	now      func() time.Time
}

// NewDeliveryWorker returns a delivery worker.
func NewDeliveryWorker(db *sql.DB, webhooks *WebhookStore, sender WebhookSender, logger *slog.Logger) (*DeliveryWorker, error) {
	if db == nil || webhooks == nil || sender == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "monitoring.NewDeliveryWorker",
			"database, webhook store and sender are required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &DeliveryWorker{db: db, webhooks: webhooks, sender: sender, logger: logger, now: time.Now}, nil
}

// RunOnce processes the due deliveries, bounded per pass.
func (w *DeliveryWorker) RunOnce(ctx context.Context) error {
	const op = "monitoring.DeliveryWorker.RunOnce"
	now := w.now().UnixMilli()
	// Reclaim deliveries stuck in DELIVERING after a crash.
	if _, err := w.db.ExecContext(ctx, `
		UPDATE monitor_deliveries SET state = 'PENDING', updated_at_ms = ?
		WHERE state = 'DELIVERING' AND updated_at_ms < ?`, now, now-2*60*1000); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "reclaim deliveries: %v", err)
	}
	rows, err := w.db.QueryContext(ctx, `
		SELECT id, event_id, transition, attempts FROM monitor_deliveries
		WHERE state = 'PENDING' AND next_attempt_at_ms <= ?
		ORDER BY next_attempt_at_ms ASC LIMIT 20`, now)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "read due deliveries: %v", err)
	}
	type due struct {
		id, eventID, transition string
		attempts                int
	}
	var pending []due
	for rows.Next() {
		var item due
		if err := rows.Scan(&item.id, &item.eventID, &item.transition, &item.attempts); err != nil {
			rows.Close()
			return core.NewErrorf(core.ErrUnavailable, op, "scan delivery: %v", err)
		}
		pending = append(pending, item)
	}
	if err := rows.Close(); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "close deliveries: %v", err)
	}
	for _, item := range pending {
		if err := w.deliver(ctx, item.id, item.eventID, Transition(item.transition), item.attempts); err != nil {
			w.logger.Warn("webhook delivery failed", slog.String("delivery_id", item.id))
		}
	}
	return nil
}

func (w *DeliveryWorker) deliver(ctx context.Context, deliveryID, eventID string, transition Transition, attempts int) error {
	result, err := w.db.ExecContext(ctx, `
		UPDATE monitor_deliveries SET state = 'DELIVERING', updated_at_ms = ?
		WHERE id = ? AND state = 'PENDING'`, w.now().UnixMilli(), deliveryID)
	if err != nil {
		return err
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return nil
	}
	fail := func(code string, permanent bool) error {
		nextAttempts := attempts + 1
		nextState := "PENDING"
		nextAt := w.now().Add(backoff(nextAttempts)).UnixMilli()
		if permanent || nextAttempts >= maxDeliveryAttempts {
			nextState = "FAILED"
		}
		if _, err := w.db.ExecContext(ctx, `
			UPDATE monitor_deliveries SET state = ?, attempts = ?, next_attempt_at_ms = ?,
				last_error_code = ?, updated_at_ms = ? WHERE id = ?`,
			nextState, nextAttempts, nextAt, code, w.now().UnixMilli(), deliveryID); err != nil {
			return err
		}
		return &DeliveryError{Code: code, Permanent: permanent}
	}
	target, secret, err := w.webhooks.loadSecret(ctx)
	if err != nil {
		return fail("WEBHOOK_UNAVAILABLE", false)
	}
	event, err := w.loadEvent(ctx, eventID)
	if err != nil {
		return fail("EVENT_UNAVAILABLE", false)
	}
	body, err := webhookPayload(event, transition, w.now())
	if err != nil {
		return fail("PAYLOAD_FAILED", true)
	}
	sendCtx, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()
	if err := w.sender.Send(sendCtx, target, secret, body); err != nil {
		var deliveryErr *DeliveryError
		if errors.As(err, &deliveryErr) {
			return fail(deliveryErr.Code, deliveryErr.Permanent)
		}
		return fail("DELIVERY_FAILED", false)
	}
	if _, err := w.db.ExecContext(ctx, `
		UPDATE monitor_deliveries SET state = 'SUCCEEDED', attempts = attempts + 1,
			updated_at_ms = ? WHERE id = ?`, w.now().UnixMilli(), deliveryID); err != nil {
		return err
	}
	return nil
}

func (w *DeliveryWorker) loadEvent(ctx context.Context, eventID string) (*Event, error) {
	return scanEvent(w.db.QueryRowContext(ctx, eventColumns+` WHERE id = ?`, eventID))
}

func backoff(attempt int) time.Duration {
	switch attempt {
	case 1:
		return 10 * time.Second
	case 2:
		return 60 * time.Second
	default:
		return 5 * time.Minute
	}
}

type webhookEnvelope struct {
	Version     int          `json:"version"`
	Transition  string       `json:"transition"`
	EmittedAtMs int64        `json:"emitted_at_ms"`
	Event       webhookEvent `json:"event"`
}

type webhookEvent struct {
	ID              string `json:"id"`
	Fingerprint     string `json:"fingerprint"`
	Kind            string `json:"kind"`
	Severity        string `json:"severity"`
	State           string `json:"state"`
	NodeID          string `json:"node_id,omitempty"`
	ResourceType    string `json:"resource_type,omitempty"`
	ResourceID      string `json:"resource_id,omitempty"`
	Title           string `json:"title"`
	OccurrenceCount int    `json:"occurrence_count"`
	FirstSeenAtMs   int64  `json:"first_seen_at_ms"`
	LastSeenAtMs    int64  `json:"last_seen_at_ms"`
}

func webhookPayload(event *Event, transition Transition, now time.Time) ([]byte, error) {
	return json.Marshal(webhookEnvelope{
		Version: 1, Transition: string(transition), EmittedAtMs: now.UnixMilli(),
		Event: webhookEvent{
			ID: event.ID, Fingerprint: event.Fingerprint, Kind: event.Kind,
			Severity: string(event.Severity), State: string(event.State), NodeID: event.NodeID,
			ResourceType: event.ResourceType, ResourceID: event.ResourceID,
			Title: event.Title, OccurrenceCount: event.OccurrenceCount,
			FirstSeenAtMs: event.FirstSeenAtMs, LastSeenAtMs: event.LastSeenAtMs,
		},
	})
}

// SignWebhook returns the hex HMAC-SHA-256 of timestamp + "." + body.
func SignWebhook(secret []byte, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// HTTPSender is the production webhook sender. It uses a dialer that rejects
// every forbidden address after DNS resolution, disables redirects and bounds
// the response read.
type HTTPSender struct {
	client *http.Client
}

// NewHTTPSender returns a sender.
func NewHTTPSender() *HTTPSender {
	dialer := &net.Dialer{Timeout: deliveryTimeout}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			return safeDial(ctx, dialer, address)
		},
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2: false,
	}
	return &HTTPSender{client: &http.Client{
		Transport: transport,
		Timeout:   deliveryTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("webhook redirects are not allowed")
		},
	}}
}

// Send delivers one signed request.
func (s *HTTPSender) Send(ctx context.Context, target string, secret []byte, body []byte) error {
	normalized, err := ValidateWebhookURL(target)
	if err != nil {
		return &DeliveryError{Code: "INVALID_TARGET", Permanent: true, Cause: err}
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, normalized, bytes.NewReader(body))
	if err != nil {
		return &DeliveryError{Code: "REQUEST_FAILED", Permanent: true, Cause: err}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "NetDock-Monitor/1")
	request.Header.Set("X-NetDock-Timestamp", timestamp)
	request.Header.Set("X-NetDock-Signature", "sha256="+SignWebhook(secret, timestamp, body))
	response, err := s.client.Do(request)
	if err != nil {
		return &DeliveryError{Code: "NETWORK", Cause: err}
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxWebhookBodyRead))
	switch {
	case response.StatusCode >= 200 && response.StatusCode < 300:
		return nil
	case response.StatusCode >= 400 && response.StatusCode < 500:
		return &DeliveryError{Code: "HTTP_" + strconv.Itoa(response.StatusCode), Permanent: true}
	default:
		return &DeliveryError{Code: "HTTP_" + strconv.Itoa(response.StatusCode)}
	}
}

// safeDial resolves the destination and dials only an allowed address. It
// rejects the host if any resolved address is forbidden, defeating DNS
// rebinding to internal ranges.
func safeDial(ctx context.Context, dialer *net.Dialer, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip != nil {
		if forbiddenIP(ip) {
			return nil, fmt.Errorf("webhook destination is forbidden")
		}
		return dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addresses) == 0 {
		return nil, fmt.Errorf("webhook host could not be resolved")
	}
	var target net.IP
	for _, item := range addresses {
		if forbiddenIP(item.IP) {
			return nil, fmt.Errorf("webhook host resolves to a forbidden address")
		}
		if target == nil {
			target = item.IP
		}
	}
	return dialer.DialContext(ctx, "tcp", net.JoinHostPort(target.String(), port))
}
