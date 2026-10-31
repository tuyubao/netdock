package traffic

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidReportQuery marks a traffic report that violates the reviewed
// bounds. Every report must carry an explicit node and time range.
var ErrInvalidReportQuery = errors.New("traffic: invalid report query")

// Report bounds. They keep every aggregation bounded in rows and buckets.
const (
	// MaxReportSpanMs caps an explicit time range (366 days).
	MaxReportSpanMs int64 = 366 * 24 * 60 * 60 * 1000
	// MinBucketMs and MaxBucketMs bound the series bucket size.
	MinBucketMs int64 = 60 * 1000
	MaxBucketMs int64 = 24 * 60 * 60 * 1000
	// DefaultBucketMs is one hour.
	DefaultBucketMs int64 = 60 * 60 * 1000
	// MaxReportBuckets caps the number of series buckets.
	MaxReportBuckets = 2000
	// DefaultRankingLimit and MaxRankingLimit bound the ranking rows.
	DefaultRankingLimit = 50
	MaxRankingLimit     = 100
	// reportMetadataLimit bounds the epochs/gaps attached to a report.
	reportMetadataLimit = 200
)

// SeriesQuery selects a bounded traffic time series.
type SeriesQuery struct {
	// NodeID is required.
	NodeID string
	// UserID optionally restricts the series to one user.
	UserID string
	// SinceMs is inclusive and UntilMs is exclusive; both are required.
	SinceMs, UntilMs int64
	// BucketMs is the aggregation bucket; zero uses the default.
	BucketMs int64
}

// SeriesPoint is one observed bucket. Only ledgered bytes are counted; a
// gap is never represented as a zero or estimated point.
type SeriesPoint struct {
	// BucketStartMs is the UTC bucket start.
	BucketStartMs int64 `json:"bucket_start_ms"`
	// UplinkBytes and DownlinkBytes are the ledgered sums.
	UplinkBytes   int64 `json:"uplink_bytes"`
	DownlinkBytes int64 `json:"downlink_bytes"`
}

// ReportEpoch is the integrity view of one epoch overlapping the range.
type ReportEpoch struct {
	ID              string `json:"id"`
	Integrity       string `json:"integrity"`
	Anomaly         string `json:"anomaly_reason,omitempty"`
	OpenedAtMs      int64  `json:"opened_at_ms"`
	LastSampledAtMs *int64 `json:"last_sampled_at_ms,omitempty"`
	ClosedAtMs      *int64 `json:"closed_at_ms,omitempty"`
}

// ReportGap is one traffic gap overlapping the range. It marks unknown
// traffic; the report never fabricates bytes for it.
type ReportGap struct {
	ID               string  `json:"id"`
	EpochID          string  `json:"epoch_id"`
	RuntimeKey       *string `json:"runtime_key,omitempty"`
	Reason           string  `json:"reason"`
	StartedAtMs      int64   `json:"started_at_ms"`
	EndedAtMs        *int64  `json:"ended_at_ms,omitempty"`
	LastKnownCounter *int64  `json:"last_known_counter,omitempty"`
}

// SeriesReport is a bounded series with its integrity context.
type SeriesReport struct {
	NodeID          string        `json:"node_id"`
	SinceMs         int64         `json:"since_ms"`
	UntilMs         int64         `json:"until_ms"`
	BucketMs        int64         `json:"bucket_ms"`
	Points          []SeriesPoint `json:"points"`
	Epochs          []ReportEpoch `json:"epochs"`
	Gaps            []ReportGap   `json:"gaps"`
	Integrity       string        `json:"integrity"`
	EpochsTruncated bool          `json:"epochs_truncated"`
	GapsTruncated   bool          `json:"gaps_truncated"`
}

// RankingQuery selects a bounded user ranking.
type RankingQuery struct {
	// NodeID is required.
	NodeID string
	// SinceMs is inclusive and UntilMs is exclusive; both are required.
	SinceMs, UntilMs int64
	// Limit is the number of users (default 50, max 100).
	Limit int
}

// RankingEntry is one user's ledgered total in the range.
type RankingEntry struct {
	UserID        string `json:"user_id"`
	DisplayName   string `json:"display_name"`
	UplinkBytes   int64  `json:"uplink_bytes"`
	DownlinkBytes int64  `json:"downlink_bytes"`
	TotalBytes    int64  `json:"total_bytes"`
}

// RankingReport is a bounded ranking with its integrity context.
type RankingReport struct {
	NodeID          string         `json:"node_id"`
	SinceMs         int64          `json:"since_ms"`
	UntilMs         int64          `json:"until_ms"`
	Entries         []RankingEntry `json:"entries"`
	Epochs          []ReportEpoch  `json:"epochs"`
	Gaps            []ReportGap    `json:"gaps"`
	Integrity       string         `json:"integrity"`
	EpochsTruncated bool           `json:"epochs_truncated"`
	GapsTruncated   bool           `json:"gaps_truncated"`
}

// Series returns the ledgered time series of a node.
func (r *Repository) Series(ctx context.Context, query SeriesQuery) (*SeriesReport, error) {
	if err := validateSeries(query); err != nil {
		return nil, err
	}
	bucket := query.BucketMs
	if bucket == 0 {
		bucket = DefaultBucketMs
	}
	sqlText := `
		SELECT (observed_at_ms / ?) * ? AS bucket_start, direction, COALESCE(SUM(delta_bytes), 0)
		FROM usage_ledger
		WHERE node_id = ? AND observed_at_ms >= ? AND observed_at_ms < ?`
	args := []any{bucket, bucket, query.NodeID, query.SinceMs, query.UntilMs}
	if userID := strings.TrimSpace(query.UserID); userID != "" {
		sqlText += ` AND user_id = ?`
		args = append(args, userID)
	}
	sqlText += ` GROUP BY bucket_start, direction ORDER BY bucket_start ASC`
	rows, err := r.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("traffic: read series: %w", err)
	}
	defer rows.Close()
	var order []int64
	points := map[int64]*SeriesPoint{}
	for rows.Next() {
		var (
			bucketStart int64
			direction   string
			bytes       int64
		)
		if err := rows.Scan(&bucketStart, &direction, &bytes); err != nil {
			return nil, fmt.Errorf("traffic: scan series: %w", err)
		}
		point, ok := points[bucketStart]
		if !ok {
			point = &SeriesPoint{BucketStartMs: bucketStart}
			points[bucketStart] = point
			order = append(order, bucketStart)
		}
		switch direction {
		case "UPLINK":
			point.UplinkBytes = bytes
		case "DOWNLINK":
			point.DownlinkBytes = bytes
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("traffic: read series: %w", err)
	}
	report := &SeriesReport{
		NodeID: query.NodeID, SinceMs: query.SinceMs, UntilMs: query.UntilMs,
		BucketMs: bucket, Points: make([]SeriesPoint, 0, len(order)),
	}
	for _, bucketStart := range order {
		report.Points = append(report.Points, *points[bucketStart])
	}
	if err := r.fillIntegrity(ctx, query.NodeID, query.SinceMs, query.UntilMs,
		&report.Epochs, &report.Gaps, &report.Integrity, &report.EpochsTruncated, &report.GapsTruncated); err != nil {
		return nil, err
	}
	return report, nil
}

// Ranking returns the ledgered per-user totals of a node. Unknown traffic is
// never distributed to users or estimated.
func (r *Repository) Ranking(ctx context.Context, query RankingQuery) (*RankingReport, error) {
	if err := validateRanking(query); err != nil {
		return nil, err
	}
	limit := query.Limit
	if limit == 0 {
		limit = DefaultRankingLimit
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT l.user_id, u.display_name,
		       COALESCE(SUM(CASE WHEN l.direction = 'UPLINK' THEN l.delta_bytes ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN l.direction = 'DOWNLINK' THEN l.delta_bytes ELSE 0 END), 0)
		FROM usage_ledger l JOIN users u ON u.id = l.user_id
		WHERE l.node_id = ? AND l.observed_at_ms >= ? AND l.observed_at_ms < ?
		GROUP BY l.user_id, u.display_name
		ORDER BY (COALESCE(SUM(l.delta_bytes), 0)) DESC, l.user_id ASC
		LIMIT ?`, query.NodeID, query.SinceMs, query.UntilMs, limit)
	if err != nil {
		return nil, fmt.Errorf("traffic: read ranking: %w", err)
	}
	defer rows.Close()
	report := &RankingReport{
		NodeID: query.NodeID, SinceMs: query.SinceMs, UntilMs: query.UntilMs,
		Entries: []RankingEntry{},
	}
	for rows.Next() {
		var entry RankingEntry
		if err := rows.Scan(&entry.UserID, &entry.DisplayName,
			&entry.UplinkBytes, &entry.DownlinkBytes); err != nil {
			return nil, fmt.Errorf("traffic: scan ranking: %w", err)
		}
		entry.TotalBytes = entry.UplinkBytes + entry.DownlinkBytes
		report.Entries = append(report.Entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("traffic: read ranking: %w", err)
	}
	if err := r.fillIntegrity(ctx, query.NodeID, query.SinceMs, query.UntilMs,
		&report.Epochs, &report.Gaps, &report.Integrity, &report.EpochsTruncated, &report.GapsTruncated); err != nil {
		return nil, err
	}
	return report, nil
}

// fillIntegrity attaches the overlapping epochs and gaps. The caller's
// report never claims continuity beyond these observations.
func (r *Repository) fillIntegrity(ctx context.Context, nodeID string, since, until int64,
	epochs *[]ReportEpoch, gaps *[]ReportGap, integrity *string, epochsTruncated, gapsTruncated *bool) error {
	epochRows, err := r.db.QueryContext(ctx, `
		SELECT id, integrity_status, anomaly_reason, opened_at_ms, last_sampled_at_ms, closed_at_ms
		FROM core_epochs
		WHERE node_id = ? AND (closed_at_ms IS NULL OR closed_at_ms >= ?) AND opened_at_ms < ?
		ORDER BY opened_at_ms ASC LIMIT ?`, nodeID, since, until, reportMetadataLimit+1)
	if err != nil {
		return fmt.Errorf("traffic: read report epochs: %w", err)
	}
	defer epochRows.Close()
	var list []Epoch
	for epochRows.Next() {
		var (
			epoch   Epoch
			anomaly sql.NullString
			last    sql.NullInt64
			closed  sql.NullInt64
		)
		if err := epochRows.Scan(&epoch.ID, &epoch.Integrity, &anomaly,
			&epoch.OpenedAtMs, &last, &closed); err != nil {
			return fmt.Errorf("traffic: scan report epoch: %w", err)
		}
		if anomaly.Valid {
			value := anomaly.String
			epoch.Anomaly = &value
		}
		if last.Valid {
			value := last.Int64
			epoch.LastSampledAtMs = &value
		}
		if closed.Valid {
			value := closed.Int64
			epoch.ClosedAtMs = &value
		}
		list = append(list, epoch)
	}
	if err := epochRows.Err(); err != nil {
		return fmt.Errorf("traffic: read report epochs: %w", err)
	}
	if len(list) > reportMetadataLimit {
		list = list[:reportMetadataLimit]
		*epochsTruncated = true
	}
	for _, epoch := range list {
		item := ReportEpoch{
			ID: epoch.ID, Integrity: epoch.Integrity, OpenedAtMs: epoch.OpenedAtMs,
			LastSampledAtMs: epoch.LastSampledAtMs, ClosedAtMs: epoch.ClosedAtMs,
		}
		if epoch.Anomaly != nil {
			item.Anomaly = *epoch.Anomaly
		}
		*epochs = append(*epochs, item)
	}
	if *epochs == nil {
		*epochs = []ReportEpoch{}
	}

	gapRows, err := r.db.QueryContext(ctx, `
		SELECT id, core_epoch_id, runtime_key, reason, started_at_ms, ended_at_ms, last_known_counter
		FROM traffic_gaps
		WHERE node_id = ? AND (ended_at_ms IS NULL OR ended_at_ms >= ?) AND started_at_ms < ?
		ORDER BY started_at_ms ASC LIMIT ?`, nodeID, since, until, reportMetadataLimit+1)
	if err != nil {
		return fmt.Errorf("traffic: read report gaps: %w", err)
	}
	defer gapRows.Close()
	for gapRows.Next() {
		var (
			gap        ReportGap
			runtimeKey sql.NullString
			endedAt    sql.NullInt64
			lastKnown  sql.NullInt64
		)
		if err := gapRows.Scan(&gap.ID, &gap.EpochID, &runtimeKey, &gap.Reason,
			&gap.StartedAtMs, &endedAt, &lastKnown); err != nil {
			return fmt.Errorf("traffic: scan report gap: %w", err)
		}
		if runtimeKey.Valid {
			value := runtimeKey.String
			gap.RuntimeKey = &value
		}
		if endedAt.Valid {
			value := endedAt.Int64
			gap.EndedAtMs = &value
		}
		if lastKnown.Valid {
			value := lastKnown.Int64
			gap.LastKnownCounter = &value
		}
		*gaps = append(*gaps, gap)
	}
	if err := gapRows.Err(); err != nil {
		return fmt.Errorf("traffic: read report gaps: %w", err)
	}
	if len(*gaps) > reportMetadataLimit {
		*gaps = (*gaps)[:reportMetadataLimit]
		*gapsTruncated = true
	}
	if *gaps == nil {
		*gaps = []ReportGap{}
	}
	*integrity = integrityOf(list)
	return nil
}

// integrityOf summarizes the epochs overlapping the range.
func integrityOf(epochs []Epoch) string {
	if len(epochs) == 0 {
		return "UNKNOWN"
	}
	var incomplete, open, complete bool
	for _, epoch := range epochs {
		switch epoch.Integrity {
		case "INCOMPLETE":
			incomplete = true
		case "OPEN":
			open = true
		case "COMPLETE":
			complete = true
		}
	}
	switch {
	case incomplete:
		return "INCOMPLETE"
	case open && complete:
		return "PARTIAL"
	case open:
		return "OPEN"
	default:
		return "COMPLETE"
	}
}

func validateSeries(query SeriesQuery) error {
	if err := validateReportRange(query.NodeID, query.SinceMs, query.UntilMs); err != nil {
		return err
	}
	bucket := query.BucketMs
	if bucket == 0 {
		bucket = DefaultBucketMs
	}
	if bucket < MinBucketMs || bucket > MaxBucketMs {
		return fmt.Errorf("%w: bucket must be between %d and %d ms",
			ErrInvalidReportQuery, MinBucketMs, MaxBucketMs)
	}
	buckets := (query.UntilMs - query.SinceMs + bucket - 1) / bucket
	if buckets > MaxReportBuckets {
		return fmt.Errorf("%w: the range needs %d buckets, the maximum is %d",
			ErrInvalidReportQuery, buckets, MaxReportBuckets)
	}
	if len(strings.TrimSpace(query.UserID)) > 128 {
		return fmt.Errorf("%w: user_id is too long", ErrInvalidReportQuery)
	}
	return nil
}

func validateRanking(query RankingQuery) error {
	if err := validateReportRange(query.NodeID, query.SinceMs, query.UntilMs); err != nil {
		return err
	}
	if query.Limit < 0 || query.Limit > MaxRankingLimit {
		return fmt.Errorf("%w: limit must be between 0 and %d", ErrInvalidReportQuery, MaxRankingLimit)
	}
	return nil
}

func validateReportRange(nodeID string, since, until int64) error {
	if strings.TrimSpace(nodeID) == "" {
		return fmt.Errorf("%w: node_id is required", ErrInvalidReportQuery)
	}
	if since <= 0 || until <= 0 {
		return fmt.Errorf("%w: since_ms and until_ms are required", ErrInvalidReportQuery)
	}
	if until <= since {
		return fmt.Errorf("%w: until_ms must be greater than since_ms", ErrInvalidReportQuery)
	}
	if until-since > MaxReportSpanMs {
		return fmt.Errorf("%w: the time range exceeds %d days",
			ErrInvalidReportQuery, MaxReportSpanMs/(24*60*60*1000))
	}
	return nil
}
