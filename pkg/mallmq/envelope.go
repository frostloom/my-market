// Package mallmq provides transport only; business commits must precede ACK.
package mallmq

import (
	"encoding/json"
	"errors"
	"strings"
)

type Envelope struct {
	EventID          string          `json:"event_id"`
	EventType        string          `json:"event_type"`
	SchemaVersion    uint32          `json:"schema_version"`
	AggregateID      string          `json:"aggregate_id"`
	AggregateVersion uint64          `json:"aggregate_version"`
	OccurredAtMs     int64           `json:"occurred_at_ms"`
	Payload          json.RawMessage `json:"payload"`
}

func (e Envelope) Validate() error {
	if strings.TrimSpace(e.EventID) == "" || strings.TrimSpace(e.EventType) == "" || strings.TrimSpace(e.AggregateID) == "" || e.SchemaVersion == 0 || e.AggregateVersion == 0 || e.OccurredAtMs <= 0 {
		return errors.New("mallmq: envelope requires identity, positive versions and timestamp")
	}
	if !json.Valid(e.Payload) || string(e.Payload) == "null" {
		return errors.New("mallmq: envelope requires JSON payload")
	}
	return nil
}
