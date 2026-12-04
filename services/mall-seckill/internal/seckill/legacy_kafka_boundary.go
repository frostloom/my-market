package seckill

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/segmentio/kafka-go"
)

// Legacy cutover Kafka boundary. The legacy Kafka transport is retained
// (billing.events is untouched); the cutover tool only reads it. A drain proof is
// per-partition: a total lag of zero can hide one over-consumed partition and one
// lagging partition, so only an exact contiguous partition snapshot counts.
const (
	// LegacyKafkaTopic is the original legacy reservation topic. The cutover tool
	// never accepts a renamed topic: another topic would not be the old traffic.
	LegacyKafkaTopic = "seckill.orders"
	// LegacyKafkaGroupDefault is the established original consumer group
	// (cmd/consumer KAFKA_CONSUMER_GROUP default). A tool must never invent a new
	// group to make a partition look committed.
	LegacyKafkaGroupDefault = "seckill-persist"
	// legacyMaxPartitions bounds a single snapshot; an unbounded partition list is
	// an operational error, not something to page through while holding SQL locks.
	legacyMaxPartitions = 1024
)

// ErrLegacyKafkaBoundary marks a boundary snapshot that cannot be trusted as a
// drain proof (missing group, uncommitted -1 offset, truncated/duplicate/extra
// partition, read error). Every such state fails closed; none is coerced to 0.
var ErrLegacyKafkaBoundary = errors.New("seckill: legacy kafka boundary is not a trustworthy drain proof")

// LegacyPartitionBoundary is one partition's point-in-time boundary.
// HighWatermark is the NEXT offset to be written (Kafka's log end offset), not
// the index of the last message; CommittedOffset is the group's committed next
// offset. Drained means CommittedOffset >= HighWatermark for every partition.
type LegacyPartitionBoundary struct {
	Partition       int   `json:"partition"`
	HighWatermark   int64 `json:"high_watermark"`
	CommittedOffset int64 `json:"committed_offset"`
}

// LegacyKafkaBoundary is the exact ordered snapshot of one topic/group pair.
type LegacyKafkaBoundary struct {
	Topic      string
	Group      string
	Partitions []LegacyPartitionBoundary
}

// Drained reports whether the snapshot is a complete, contiguous, fully consumed
// boundary. The empty sentinel (frozen but not yet proven) is never drained.
func (b LegacyKafkaBoundary) Drained() bool {
	if len(b.Partitions) == 0 {
		return false
	}
	return validateLegacyPartitions(b.Partitions) == nil && allCommitted(b.Partitions)
}

func allCommitted(parts []LegacyPartitionBoundary) bool {
	for _, p := range parts {
		if p.CommittedOffset < p.HighWatermark {
			return false
		}
	}
	return true
}

// validateLegacyPartitions accepts only sorted contiguous partition ids starting
// at 0, each with non-negative bounded offsets. Duplicate, gapped, reordered or
// out-of-range ids are rejected so a truncated response cannot look complete.
func validateLegacyPartitions(parts []LegacyPartitionBoundary) error {
	if len(parts) > legacyMaxPartitions {
		return fmt.Errorf("%w: partition count %d exceeds bound", ErrLegacyKafkaBoundary, len(parts))
	}
	for i, p := range parts {
		if p.Partition != i {
			return fmt.Errorf("%w: partition id %d at position %d", ErrLegacyKafkaBoundary, p.Partition, i)
		}
		if p.HighWatermark < 0 || p.CommittedOffset < 0 {
			return fmt.Errorf("%w: negative offset on partition %d", ErrLegacyKafkaBoundary, p.Partition)
		}
	}
	return nil
}

// EncodeLegacyBoundary renders the canonical authoritative raw snapshot. The
// byte layout is fixed (sorted partitions, compact object keys, decimal integers)
// so the same observation always produces the same stored proof. The empty
// sentinel encodes as exactly "[]".
func EncodeLegacyBoundary(b LegacyKafkaBoundary) ([]byte, error) {
	if err := validateLegacyPartitions(b.Partitions); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.WriteByte('[')
	for i, p := range b.Partitions {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`{"partition":`)
		buf.WriteString(strconv.Itoa(p.Partition))
		buf.WriteString(`,"high_watermark":`)
		buf.WriteString(strconv.FormatInt(p.HighWatermark, 10))
		buf.WriteString(`,"committed_offset":`)
		buf.WriteString(strconv.FormatInt(p.CommittedOffset, 10))
		buf.WriteByte('}')
	}
	buf.WriteByte(']')
	return buf.Bytes(), nil
}

// DecodeLegacyBoundary strictly parses a stored raw boundary. Duplicate object
// keys, unknown keys, nulls, non-integer or out-of-range numbers, unsorted or
// gapped partitions are all rejected. "[]" decodes to the empty sentinel.
func DecodeLegacyBoundary(raw []byte) (LegacyKafkaBoundary, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return LegacyKafkaBoundary{}, fmt.Errorf("%w: %v", ErrLegacyKafkaBoundary, err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '[' {
		return LegacyKafkaBoundary{}, fmt.Errorf("%w: raw boundary is not an array", ErrLegacyKafkaBoundary)
	}
	parts := make([]LegacyPartitionBoundary, 0, 4)
	for dec.More() {
		if len(parts) >= legacyMaxPartitions {
			return LegacyKafkaBoundary{}, fmt.Errorf("%w: partition count exceeds bound", ErrLegacyKafkaBoundary)
		}
		p, err := decodeLegacyPartition(dec)
		if err != nil {
			return LegacyKafkaBoundary{}, err
		}
		parts = append(parts, p)
	}
	if tok, err = dec.Token(); err != nil {
		return LegacyKafkaBoundary{}, fmt.Errorf("%w: %v", ErrLegacyKafkaBoundary, err)
	} else if delim, ok := tok.(json.Delim); !ok || delim != ']' {
		return LegacyKafkaBoundary{}, fmt.Errorf("%w: raw boundary array not closed", ErrLegacyKafkaBoundary)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return LegacyKafkaBoundary{}, fmt.Errorf("%w: trailing JSON value", ErrLegacyKafkaBoundary)
		}
		return LegacyKafkaBoundary{}, fmt.Errorf("%w: %v", ErrLegacyKafkaBoundary, err)
	}
	if err := validateLegacyPartitions(parts); err != nil {
		return LegacyKafkaBoundary{}, err
	}
	return LegacyKafkaBoundary{Partitions: parts}, nil
}

func decodeLegacyPartition(dec *json.Decoder) (LegacyPartitionBoundary, error) {
	var p LegacyPartitionBoundary
	tok, err := dec.Token()
	if err != nil {
		return p, fmt.Errorf("%w: %v", ErrLegacyKafkaBoundary, err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return p, fmt.Errorf("%w: partition entry is not an object", ErrLegacyKafkaBoundary)
	}
	seen := map[string]bool{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return p, fmt.Errorf("%w: %v", ErrLegacyKafkaBoundary, err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return p, fmt.Errorf("%w: invalid partition key", ErrLegacyKafkaBoundary)
		}
		if seen[key] {
			return p, fmt.Errorf("%w: duplicate partition key %s", ErrLegacyKafkaBoundary, key)
		}
		seen[key] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return p, fmt.Errorf("%w: %v", ErrLegacyKafkaBoundary, err)
		}
		switch key {
		case "partition":
			n, err := legacyExactInt(value, 0, legacyMaxPartitions-1)
			if err != nil {
				return p, err
			}
			p.Partition = int(n)
		case "high_watermark":
			n, err := legacyExactInt(value, 0, 1<<62)
			if err != nil {
				return p, err
			}
			p.HighWatermark = n
		case "committed_offset":
			n, err := legacyExactInt(value, 0, 1<<62)
			if err != nil {
				return p, err
			}
			p.CommittedOffset = n
		default:
			return p, fmt.Errorf("%w: unknown partition field %s", ErrLegacyKafkaBoundary, key)
		}
	}
	if tok, err = dec.Token(); err != nil {
		return p, fmt.Errorf("%w: %v", ErrLegacyKafkaBoundary, err)
	} else if delim, ok := tok.(json.Delim); !ok || delim != '}' {
		return p, fmt.Errorf("%w: partition object not closed", ErrLegacyKafkaBoundary)
	}
	for _, key := range []string{"partition", "high_watermark", "committed_offset"} {
		if !seen[key] {
			return p, fmt.Errorf("%w: missing partition field %s", ErrLegacyKafkaBoundary, key)
		}
	}
	return p, nil
}

// legacyExactInt accepts a JSON integer token only: no null, string, fraction or
// exponent, and no value outside [lo,hi].
func legacyExactInt(raw json.RawMessage, lo, hi int64) (int64, error) {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return 0, fmt.Errorf("%w: null boundary value", ErrLegacyKafkaBoundary)
	}
	if strings.ContainsAny(text, ".eE+") {
		return 0, fmt.Errorf("%w: non-integer boundary value %q", ErrLegacyKafkaBoundary, text)
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%w: boundary value out of range %q", ErrLegacyKafkaBoundary, text)
	}
	return n, nil
}

// LegacyKafkaPartition is one topic partition's metadata plus the leader address
// a read-only offset request must target.
type LegacyKafkaPartition struct {
	Topic      string
	ID         int
	LeaderHost string
	LeaderPort int
}

// LegacyKafkaReader is the small read-only broker surface. It is an interface so
// read errors, a missing group, truncated/duplicate partitions and uncommitted
// -1 offsets are provable without a live broker. It performs no commit/reset.
type LegacyKafkaReader interface {
	Partitions(ctx context.Context, topic string) ([]LegacyKafkaPartition, error)
	HighWatermarks(ctx context.Context, topic string, partitions []int) (map[int]int64, error)
	CommittedOffsets(ctx context.Context, group, topic string, partitions []int) (map[int]int64, error)
}

// LegacyBoundarySource captures one validated point-in-time boundary for the
// exact legacy topic and original consumer group. The topic/group identity is
// retained so the durable cutover row can never silently point elsewhere.
type LegacyBoundarySource interface {
	Snapshot(ctx context.Context) (LegacyKafkaBoundary, error)
	Topic() string
	Group() string
}

type legacyBoundarySource struct {
	reader LegacyKafkaReader
	topic  string
	group  string
}

// NewLegacyBoundarySource binds a reader to the one accepted legacy topic and a
// validated original group.
func NewLegacyBoundarySource(reader LegacyKafkaReader, topic, group string) (LegacyBoundarySource, error) {
	if topic != LegacyKafkaTopic {
		return nil, fmt.Errorf("%w: topic %q is not the legacy topic", ErrLegacyKafkaBoundary, topic)
	}
	if err := ValidateLegacyKafkaGroup(group); err != nil {
		return nil, err
	}
	if reader == nil {
		return nil, fmt.Errorf("%w: reader required", ErrLegacyKafkaBoundary)
	}
	return &legacyBoundarySource{reader: reader, topic: topic, group: group}, nil
}

func (s *legacyBoundarySource) Topic() string { return s.topic }
func (s *legacyBoundarySource) Group() string { return s.group }

// ValidateLegacyKafkaGroup bounds the original group name: 1..120 printable
// ASCII characters with no whitespace/control. An absent/blank group is refused
// so "no group" can never be read as "all partitions committed".
func ValidateLegacyKafkaGroup(group string) error {
	if len(group) < 1 || len(group) > 120 {
		return fmt.Errorf("%w: kafka group length", ErrLegacyKafkaBoundary)
	}
	for _, r := range group {
		if r < 0x21 || r > 0x7e {
			return fmt.Errorf("%w: kafka group must be printable ASCII without spaces", ErrLegacyKafkaBoundary)
		}
	}
	return nil
}

// Snapshot reads metadata, per-partition high watermarks and the original
// group's committed offsets, then requires an exact contiguous partition set with
// one entry each. A lagging partition is reported (not an error); a missing,
// duplicate, extra or uncommitted (-1) entry is an error.
func (s *legacyBoundarySource) Snapshot(ctx context.Context) (LegacyKafkaBoundary, error) {
	parts, err := s.reader.Partitions(ctx, s.topic)
	if err != nil {
		return LegacyKafkaBoundary{}, fmt.Errorf("%w: partition metadata: %v", ErrLegacyKafkaBoundary, err)
	}
	if len(parts) == 0 || len(parts) > legacyMaxPartitions {
		return LegacyKafkaBoundary{}, fmt.Errorf("%w: partition metadata count %d", ErrLegacyKafkaBoundary, len(parts))
	}
	ids := make([]int, len(parts))
	seen := map[int]bool{}
	for i, p := range parts {
		if p.Topic != "" && p.Topic != s.topic {
			return LegacyKafkaBoundary{}, fmt.Errorf("%w: metadata for foreign topic %q", ErrLegacyKafkaBoundary, p.Topic)
		}
		if p.ID < 0 || p.ID >= legacyMaxPartitions || seen[p.ID] {
			return LegacyKafkaBoundary{}, fmt.Errorf("%w: duplicate/out-of-range partition %d", ErrLegacyKafkaBoundary, p.ID)
		}
		seen[p.ID] = true
		ids[i] = p.ID
	}
	sort.Ints(ids)
	for i, id := range ids {
		if id != i {
			return LegacyKafkaBoundary{}, fmt.Errorf("%w: partition metadata is not contiguous 0..N-1", ErrLegacyKafkaBoundary)
		}
	}
	high, err := s.reader.HighWatermarks(ctx, s.topic, ids)
	if err != nil {
		return LegacyKafkaBoundary{}, fmt.Errorf("%w: high watermarks: %v", ErrLegacyKafkaBoundary, err)
	}
	committed, err := s.reader.CommittedOffsets(ctx, s.group, s.topic, ids)
	if err != nil {
		return LegacyKafkaBoundary{}, fmt.Errorf("%w: committed offsets: %v", ErrLegacyKafkaBoundary, err)
	}
	if len(high) != len(ids) {
		return LegacyKafkaBoundary{}, fmt.Errorf("%w: high watermark response has %d of %d partitions", ErrLegacyKafkaBoundary, len(high), len(ids))
	}
	if len(committed) != len(ids) {
		return LegacyKafkaBoundary{}, fmt.Errorf("%w: committed response has %d of %d partitions", ErrLegacyKafkaBoundary, len(committed), len(ids))
	}
	out := LegacyKafkaBoundary{Topic: s.topic, Group: s.group, Partitions: make([]LegacyPartitionBoundary, 0, len(ids))}
	for _, id := range ids {
		h, ok := high[id]
		if !ok {
			return LegacyKafkaBoundary{}, fmt.Errorf("%w: missing high watermark for partition %d", ErrLegacyKafkaBoundary, id)
		}
		c, ok := committed[id]
		if !ok {
			return LegacyKafkaBoundary{}, fmt.Errorf("%w: missing committed offset for partition %d", ErrLegacyKafkaBoundary, id)
		}
		if h < 0 || c < 0 {
			return LegacyKafkaBoundary{}, fmt.Errorf("%w: uncommitted/negative offset on partition %d", ErrLegacyKafkaBoundary, id)
		}
		out.Partitions = append(out.Partitions, LegacyPartitionBoundary{Partition: id, HighWatermark: h, CommittedOffset: c})
	}
	if err := validateLegacyPartitions(out.Partitions); err != nil {
		return LegacyKafkaBoundary{}, err
	}
	return out, nil
}

// kafkaLegacyReader is the thin public-API adapter. It never commits, resets or
// deletes offsets and never creates a topic.
type kafkaLegacyReader struct {
	client  *kafka.Client
	brokers []string
}

// NewKafkaLegacyBoundarySource builds a read-only source for the exact legacy
// topic and validated group. Brokers must be explicit host:port endpoints.
func NewKafkaLegacyBoundarySource(brokers []string, topic, group string) (LegacyBoundarySource, error) {
	clean := make([]string, 0, len(brokers))
	for _, broker := range brokers {
		broker = strings.TrimSpace(broker)
		host, port, err := net.SplitHostPort(broker)
		if err != nil || host == "" || port == "" {
			return nil, fmt.Errorf("%w: broker must be host:port", ErrLegacyKafkaBoundary)
		}
		clean = append(clean, broker)
	}
	if len(clean) == 0 {
		return nil, fmt.Errorf("%w: broker endpoint required", ErrLegacyKafkaBoundary)
	}
	reader := &kafkaLegacyReader{client: &kafka.Client{Addr: kafka.TCP(clean...), Timeout: 5 * time.Second}, brokers: clean}
	return NewLegacyBoundarySource(reader, topic, group)
}

func (r *kafkaLegacyReader) Partitions(ctx context.Context, topic string) ([]LegacyKafkaPartition, error) {
	metadata, err := r.client.Metadata(ctx, &kafka.MetadataRequest{Topics: []string{topic}})
	if err != nil {
		return nil, err
	}
	var found *kafka.Topic
	for i := range metadata.Topics {
		if metadata.Topics[i].Name != topic {
			continue
		}
		if found != nil {
			return nil, errors.New("duplicate topic metadata")
		}
		found = &metadata.Topics[i]
	}
	if found == nil {
		return nil, errors.New("topic metadata missing")
	}
	if found.Error != nil {
		return nil, found.Error
	}
	out := make([]LegacyKafkaPartition, 0, len(found.Partitions))
	for _, p := range found.Partitions {
		if p.Error != nil {
			return nil, p.Error
		}
		if p.Leader.Host == "" || p.Leader.Port <= 0 {
			return nil, fmt.Errorf("partition %d has no leader address", p.ID)
		}
		out = append(out, LegacyKafkaPartition{Topic: topic, ID: p.ID, LeaderHost: p.Leader.Host, LeaderPort: p.Leader.Port})
	}
	return out, nil
}

func (r *kafkaLegacyReader) HighWatermarks(ctx context.Context, topic string, partitions []int) (map[int]int64, error) {
	result := make(map[int]int64, len(partitions))
	// Group by leader so each ListOffsets request targets the partition's leader.
	byLeader := map[string][]int{}
	for _, id := range partitions {
		part, err := r.leaderFor(ctx, topic, id)
		if err != nil {
			return nil, err
		}
		byLeader[part] = append(byLeader[part], id)
	}
	for addr, ids := range byLeader {
		reqs := make([]kafka.OffsetRequest, len(ids))
		for i, id := range ids {
			reqs[i] = kafka.LastOffsetOf(id)
		}
		resp, err := r.client.ListOffsets(ctx, &kafka.ListOffsetsRequest{Addr: kafka.TCP(addr), Topics: map[string][]kafka.OffsetRequest{topic: reqs}})
		if err != nil {
			return nil, err
		}
		entries := resp.Topics[topic]
		if len(entries) != len(ids) {
			return nil, fmt.Errorf("list offsets returned %d of %d partitions", len(entries), len(ids))
		}
		for _, entry := range entries {
			if entry.Error != nil {
				return nil, entry.Error
			}
			if entry.LastOffset < 0 {
				return nil, fmt.Errorf("partition %d has no last offset", entry.Partition)
			}
			if _, dup := result[entry.Partition]; dup {
				return nil, fmt.Errorf("duplicate partition %d", entry.Partition)
			}
			result[entry.Partition] = entry.LastOffset
		}
	}
	return result, nil
}

// leaderFor reads one partition's leader from metadata. Metadata is bounded and
// read-only; it never mutates broker state.
func (r *kafkaLegacyReader) leaderFor(ctx context.Context, topic string, partition int) (string, error) {
	metadata, err := r.client.Metadata(ctx, &kafka.MetadataRequest{Topics: []string{topic}})
	if err != nil {
		return "", err
	}
	for _, t := range metadata.Topics {
		if t.Name != topic {
			continue
		}
		if t.Error != nil {
			return "", t.Error
		}
		for _, p := range t.Partitions {
			if p.ID != partition {
				continue
			}
			if p.Error != nil {
				return "", p.Error
			}
			if p.Leader.Host == "" || p.Leader.Port <= 0 {
				return "", fmt.Errorf("partition %d has no leader address", partition)
			}
			return net.JoinHostPort(p.Leader.Host, strconv.Itoa(p.Leader.Port)), nil
		}
		return "", fmt.Errorf("partition %d metadata missing", partition)
	}
	return "", errors.New("topic metadata missing")
}

func (r *kafkaLegacyReader) CommittedOffsets(ctx context.Context, group, topic string, partitions []int) (map[int]int64, error) {
	coordinator, err := r.client.FindCoordinator(ctx, &kafka.FindCoordinatorRequest{Addr: kafka.TCP(r.brokers[0]), Key: group, KeyType: kafka.CoordinatorKeyTypeConsumer})
	if err != nil {
		return nil, err
	}
	if coordinator.Error != nil {
		return nil, coordinator.Error
	}
	if coordinator.Coordinator == nil || coordinator.Coordinator.Host == "" || coordinator.Coordinator.Port <= 0 {
		return nil, errors.New("group coordinator missing")
	}
	addr := net.JoinHostPort(coordinator.Coordinator.Host, strconv.Itoa(coordinator.Coordinator.Port))
	resp, err := r.client.OffsetFetch(ctx, &kafka.OffsetFetchRequest{Addr: kafka.TCP(addr), GroupID: group, Topics: map[string][]int{topic: partitions}})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, resp.Error
	}
	entries := resp.Topics[topic]
	if len(entries) != len(partitions) {
		return nil, fmt.Errorf("offset fetch returned %d of %d partitions", len(entries), len(partitions))
	}
	result := make(map[int]int64, len(entries))
	for _, entry := range entries {
		if entry.Error != nil {
			return nil, entry.Error
		}
		if entry.CommittedOffset < 0 {
			return nil, fmt.Errorf("partition %d has no committed offset", entry.Partition)
		}
		if _, dup := result[entry.Partition]; dup {
			return nil, fmt.Errorf("duplicate partition %d", entry.Partition)
		}
		result[entry.Partition] = entry.CommittedOffset
	}
	for _, id := range partitions {
		if _, ok := result[id]; !ok {
			return nil, fmt.Errorf("partition %d missing from offset fetch", id)
		}
	}
	return result, nil
}
