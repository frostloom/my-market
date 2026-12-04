package mallmq

import "testing"

func validEvent() Envelope {
	return Envelope{EventID: "event-1", EventType: "created", SchemaVersion: 1, AggregateID: "order-1", AggregateVersion: 1, OccurredAtMs: 1, Payload: []byte(`{"ok":true}`)}
}
func TestEnvelopeRequiresIdentityAndVersion(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Envelope)
	}{
		{"event_id", func(e *Envelope) { e.EventID = "" }}, {"event_type", func(e *Envelope) { e.EventType = " " }}, {"schema", func(e *Envelope) { e.SchemaVersion = 0 }}, {"aggregate", func(e *Envelope) { e.AggregateID = "" }}, {"version", func(e *Envelope) { e.AggregateVersion = 0 }}, {"time", func(e *Envelope) { e.OccurredAtMs = 0 }}, {"payload", func(e *Envelope) { e.Payload = []byte(`broken`) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := validEvent()
			tt.change(&e)
			if e.Validate() == nil {
				t.Fatal("invalid envelope accepted")
			}
		})
	}
	if err := validEvent().Validate(); err != nil {
		t.Fatal(err)
	}
}
