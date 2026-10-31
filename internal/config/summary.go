package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"

	"netdock/internal/core"
)

// RevisionInboundSummary is the redacted description of one inbound in a
// revision file. It never carries a credential, TLS path or inline material.
type RevisionInboundSummary struct {
	// Tag is the inbound tag.
	Tag string `json:"tag"`
	// Protocol is the inbound protocol.
	Protocol string `json:"protocol"`
	// ListenAddress is the rendered listen address.
	ListenAddress string `json:"listen_address,omitempty"`
	// Port is the rendered port.
	Port uint32 `json:"port"`
	// Users is the number of rendered clients/users.
	Users int `json:"users"`
}

// RevisionSummary is the redacted content description of one revision.
type RevisionSummary struct {
	// Inbounds lists every rendered inbound.
	Inbounds []RevisionInboundSummary `json:"inbounds"`
	// TotalUsers is the number of rendered clients/users.
	TotalUsers int `json:"total_users"`
}

// String renders the summary as JSON for logging and diagnostics. It never
// contains draft content or a path.
func (s RevisionSummary) String() string {
	encoded, err := json.Marshal(s)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

// SummarizeRevision verifies a revision file against its recorded digest and
// returns a credential-free description of its content.
func (s *Store) SummarizeRevision(ctx context.Context, revision *Revision) (*RevisionSummary, error) {
	const op = "config.Store.SummarizeRevision"
	if revision == nil {
		return nil, core.NewError(core.ErrInvalidArgument, op, "revision is required")
	}
	content, err := os.ReadFile(revision.ContentPath)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read the revision file: %v", err)
	}
	sum := sha256.Sum256(content)
	if hex.EncodeToString(sum[:]) != revision.ContentSHA256 {
		return nil, core.NewError(core.ErrUnavailable, op,
			"the revision file does not match its recorded digest")
	}
	return summarizeContent(content)
}

func summarizeContent(content []byte) (*RevisionSummary, error) {
	const op = "config.summarizeContent"
	var document draftDocument
	if err := json.Unmarshal(content, &document); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "parse the revision content: %v", err)
	}
	summary := &RevisionSummary{Inbounds: make([]RevisionInboundSummary, 0, len(document.Inbounds))}
	for _, inbound := range document.Inbounds {
		users := len(inbound.Settings.Clients) + len(inbound.Settings.Users)
		summary.Inbounds = append(summary.Inbounds, RevisionInboundSummary{
			Tag: inbound.Tag, Protocol: inbound.Protocol, ListenAddress: inbound.Listen,
			Port: inbound.Port, Users: users,
		})
		summary.TotalUsers += users
	}
	return summary, nil
}
