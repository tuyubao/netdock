package api

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/oklog/ulid/v2"

	"netdock/internal/auth"
)

const maxIdempotentRequestBytes = 2 << 20

type captureWriter struct {
	gin.ResponseWriter
	body bytes.Buffer
}

func (w *captureWriter) Write(data []byte) (int, error) {
	w.body.Write(data)
	return w.ResponseWriter.Write(data)
}

func idempotencyMiddleware(db *sql.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead || c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}
		admin, ok := auth.AdminFrom(c)
		if !ok {
			c.Next()
			return
		}
		key := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
		if key == "" {
			key = ulid.Make().String()
		}
		c.Header("Idempotency-Key", key)
		if len(key) > 128 || strings.ContainsAny(key, "\r\n\x00") {
			writeError(c, http.StatusBadRequest, "INVALID_IDEMPOTENCY_KEY", "the idempotency key is invalid")
			return
		}
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxIdempotentRequestBytes+1))
		if err != nil || len(body) > maxIdempotentRequestBytes {
			writeError(c, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "the request body is too large")
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(body))
		hashBytes := sha256.Sum256(append([]byte(c.Request.Method+"\n"+c.Request.URL.RequestURI()+"\n"), body...))
		requestHash := hex.EncodeToString(hashBytes[:])
		route := c.FullPath()
		// Keep the replay window bounded and prevent an authenticated client
		// from growing the database without limit.
		_, _ = db.ExecContext(c.Request.Context(), `DELETE FROM api_idempotency
			WHERE created_at_ms < (CAST(strftime('%s','now') AS INTEGER)-86400)*1000`)
		result, err := db.ExecContext(c.Request.Context(), `
			INSERT OR IGNORE INTO api_idempotency
			(admin_id, method, route, idempotency_key, request_sha256, created_at_ms)
			VALUES (?, ?, ?, ?, ?, CAST(strftime('%s','now') AS INTEGER)*1000)`,
			admin.ID, c.Request.Method, route, key, requestHash)
		if err != nil {
			writeError(c, http.StatusServiceUnavailable, "UNAVAILABLE", "idempotency state is unavailable")
			return
		}
		inserted, _ := result.RowsAffected()
		if inserted == 0 {
			var storedHash, contentType string
			var status sql.NullInt64
			var response []byte
			err := db.QueryRowContext(c.Request.Context(), `
				SELECT request_sha256, status_code, COALESCE(content_type,''), response_body
				FROM api_idempotency WHERE admin_id=? AND method=? AND route=? AND idempotency_key=?`,
				admin.ID, c.Request.Method, route, key).Scan(&storedHash, &status, &contentType, &response)
			if err != nil {
				writeError(c, http.StatusServiceUnavailable, "UNAVAILABLE", "idempotency state is unavailable")
				return
			}
			if storedHash != requestHash {
				writeError(c, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "the idempotency key was already used for another request")
				return
			}
			if !status.Valid {
				writeError(c, http.StatusConflict, "REQUEST_IN_PROGRESS", "the original request is still in progress")
				return
			}
			c.Header("Idempotency-Replayed", "true")
			if contentType != "" {
				c.Header("Content-Type", contentType)
			}
			c.Abort()
			c.Status(int(status.Int64))
			_, _ = c.Writer.Write(response)
			return
		}
		capture := &captureWriter{ResponseWriter: c.Writer}
		c.Writer = capture
		c.Next()
		_, err = db.ExecContext(c.Request.Context(), `
			UPDATE api_idempotency SET status_code=?, content_type=?, response_body=?,
			completed_at_ms=CAST(strftime('%s','now') AS INTEGER)*1000
			WHERE admin_id=? AND method=? AND route=? AND idempotency_key=? AND request_sha256=?`,
			c.Writer.Status(), c.Writer.Header().Get("Content-Type"), capture.body.Bytes(),
			admin.ID, c.Request.Method, route, key, requestHash)
		if err != nil {
			c.Error(err) // response already sent; surface it to request logging.
		}
	}
}
