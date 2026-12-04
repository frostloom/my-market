package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/frostloom/my-market/pkg/mallsale"
	"github.com/frostloom/my-market/services/mall-seckill/internal/seckill"
	mysqldrv "github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrLegacyCutoverNotReady is a typed refusal for a legacy cutover operation that
// cannot be performed on the current state. It is never a silent success.
var ErrLegacyCutoverNotReady = errors.New("seckill cutover: operation not permitted")

// Legacy cutover phase values (mall_legacy_cutovers.phase).
const (
	CutoverFrozenUnconfirmed int8 = 1
	CutoverMigrating         int8 = 2
	CutoverNormalizedReady   int8 = 3
)

// Cutover report/drain budgets. Every SQL/Redis read is bounded so an operator
// command cannot hold a connection or a transaction indefinitely.
const (
	cutoverReportBudget = 5 * time.Second
	cutoverPage         = 100
	cutoverWalkBudget   = 100000
	// emptyBoundaryRaw is the frozen-but-unproven sentinel stored by FreezeLegacy.
	// It is a valid canonical JSON array, but it is never a drain proof.
	emptyBoundaryRaw = "[]"
)

// LegacyCutoverRow is the durable freeze/drain record of one legacy activity.
type LegacyCutoverRow struct {
	ID                       uint64
	ActivityID, GoodsID      uint64
	OriginalPriceCent        int64
	OrdinaryPriceCent        int64
	StartAtMs, EndAtMs       int64
	EffectiveDeadlineMs      int64
	Phase                    int8
	Confirmed                int8
	MigrationAfterOrderID    uint64
	Operator, Reason         string
	KafkaTopic, KafkaGroup   string
	KafkaBoundaryRaw         []byte
	KafkaBoundaryJSON        []byte
	CreatedAtMs, UpdatedAtMs int64
}

func (LegacyCutoverRow) TableName() string { return "mall_legacy_cutovers" }

// CutoverReport is the read-only pre-freeze/post-freeze projection. It reports the
// original unit and the ordinary-price candidate, never a normalized price.
type CutoverReport struct {
	ActivityID                 uint64
	GoodsID                    uint64
	PolicyVersion              uint32
	AllocationSource           string
	OriginalPriceCent          int64
	OrdinaryPriceCandidateCent int64
	StartAtMs, EndAtMs         int64
	Cutover                    *LegacyCutoverRow
	RedisMetaPresent           bool
	RedisGateClosed            bool
	RedisFrozen                bool
	PendingCount               int64
	TicketCounts               map[int8]int64
	UnpaidLegacyTickets        int64
	MissingOrderItems          int64
	OutboxCounts               map[string]map[int8]int64
	OutboxPending              int64
	OutboxFailed               int64
	Kafka                      *seckill.LegacyKafkaBoundary
	KafkaError                 string
	DrainedReady               bool
	Problems                   []string
}

// ValidateLegacyCutoverSchema is read-only and verifies the complete legacy
// cutover table layout: exact column types/nullability/defaults, ASCII identity
// columns, InnoDB/utf8mb4_0900_ai_ci, the unique activity key and the phase index.
// Additive tables are allowed; a partial/incompatible table is an error.
func (s *Store) ValidateLegacyCutoverSchema(ctx context.Context) error {
	zero, one := "0", "1"
	expected := map[string]managedColumnSpec{
		"activity_id":              {"bigint unsigned", "NO", nil, false},
		"goods_id":                 {"bigint unsigned", "NO", nil, false},
		"original_price_cent":      {"bigint", "NO", nil, false},
		"ordinary_price_cent":      {"bigint", "NO", &zero, false},
		"start_at_ms":              {"bigint", "NO", nil, false},
		"end_at_ms":                {"bigint", "NO", nil, false},
		"effective_deadline_ms":    {"bigint", "NO", nil, false},
		"phase":                    {"tinyint", "NO", &one, false},
		"confirmed":                {"tinyint", "NO", &zero, false},
		"migration_after_order_id": {"bigint unsigned", "NO", &zero, false},
		"operator":                 {"varchar(128)", "NO", nil, false},
		"reason":                   {"varchar(512)", "NO", nil, false},
		"kafka_topic":              {"varchar(127)", "NO", nil, true},
		"kafka_group":              {"varchar(120)", "NO", nil, true},
		"kafka_boundary_raw":       {"longblob", "NO", nil, false},
		"kafka_boundary_json":      {"json", "NO", nil, false},
		"created_at_ms":            {"bigint", "NO", nil, false},
		"updated_at_ms":            {"bigint", "NO", nil, false},
	}
	if err := s.verifyColumns(ctx, "mall_legacy_cutovers", expected); err != nil {
		return err
	}
	if err := s.verifyTableShape(ctx, "mall_legacy_cutovers"); err != nil {
		return err
	}
	indexes := map[string]managedIndexSpec{
		"PRIMARY":      {"id", 0},
		"uk_activity":  {"activity_id", 0},
		"idx_phase_id": {"phase,id", 1},
	}
	return s.verifyIndexes(ctx, "mall_legacy_cutovers", indexes)
}

// GetLegacyCutover reads the cutover row for one activity, or nil when absent.
func (s *Store) GetLegacyCutover(ctx context.Context, activityID uint64) (*LegacyCutoverRow, error) {
	if activityID == 0 || activityID > maxExactID {
		return nil, ErrLegacyCutoverNotReady
	}
	var row LegacyCutoverRow
	err := s.db.WithContext(ctx).Where("activity_id=?", activityID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// GetLegacyCutoverByID reads one cutover row by primary key, or nil when absent.
func (s *Store) GetLegacyCutoverByID(ctx context.Context, id uint64) (*LegacyCutoverRow, error) {
	if id == 0 || id > maxExactID {
		return nil, ErrLegacyCutoverNotReady
	}
	var row LegacyCutoverRow
	err := s.db.WithContext(ctx).First(&row, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// cutoverTablePresent caches the information_schema capability read once per
// Store. A missing table means "no cutover" ONLY for legacy compatibility: old
// physical schemas keep working and are never queried for a table they lack.
func (s *Store) cutoverTablePresent(ctx context.Context) (bool, error) {
	s.cutoverMu.Lock()
	defer s.cutoverMu.Unlock()
	if s.cutoverKnown {
		return s.cutoverTable, nil
	}
	var count int
	if err := s.db.WithContext(ctx).Raw("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='mall_legacy_cutovers'").Scan(&count).Error; err != nil {
		return false, err
	}
	s.cutoverKnown = true
	s.cutoverTable = count == 1
	return s.cutoverTable, nil
}

// legacyCutoverForActivity returns the cutover row when the table exists, and
// (nil,nil) when the table is absent or the activity has no row. A capability
// read error propagates; it is never coerced into "no cutover".
func (s *Store) legacyCutoverForActivity(ctx context.Context, tx *gorm.DB, activityID uint64) (*LegacyCutoverRow, error) {
	present, err := s.cutoverTablePresent(ctx)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	var row LegacyCutoverRow
	err = tx.WithContext(ctx).Where("activity_id=?", activityID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// CutoverReport builds the read-only cutover report. It holds no SQL lock and
// performs the Kafka snapshot last, so no external RPC happens under a lock.
// Every ambiguous observation becomes a visible problem; nothing is inferred.
func (s *Store) CutoverReport(ctx context.Context, activityID uint64, source seckill.LegacyBoundarySource) (*CutoverReport, error) {
	if activityID == 0 || activityID > maxExactID {
		return nil, ErrLegacyCutoverNotReady
	}
	ctx, cancel := context.WithTimeout(ctx, cutoverReportBudget)
	defer cancel()
	activity, err := s.GetActivity(ctx, activityID)
	if err != nil {
		return nil, err
	}
	if activity == nil {
		return nil, ErrNotFound
	}
	report := &CutoverReport{
		ActivityID:        activity.ID,
		GoodsID:           activity.GoodsID,
		PolicyVersion:     activity.PolicyVersion,
		AllocationSource:  activity.AllocationSource,
		OriginalPriceCent: activity.PriceCent,
		StartAtMs:         activity.StartAt.UnixMilli(),
		EndAtMs:           activity.EndAt.UnixMilli(),
		TicketCounts:      map[int8]int64{1: 0, 2: 0, 3: 0, 4: 0, 5: 0, 6: 0},
		OutboxCounts:      map[string]map[int8]int64{"create_order": {1: 0, 2: 0, 3: 0}, "restock": {1: 0, 2: 0, 3: 0}, "compensate": {1: 0, 2: 0, 3: 0}},
	}
	// Ordinary-price candidate is the CURRENT goods price, never the struck price.
	var goods struct {
		PriceCent int64 `gorm:"column:price_cent"`
	}
	err = s.db.WithContext(ctx).Table("goods").Select("price_cent").Where("id=?", activity.GoodsID).Take(&goods).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		report.Problems = append(report.Problems, "goods row missing")
	} else if err != nil {
		return nil, err
	} else {
		report.OrdinaryPriceCandidateCent = goods.PriceCent
	}
	if activity.PolicyVersion != 0 {
		report.Problems = append(report.Problems, fmt.Sprintf("activity policy_version=%d is not legacy", activity.PolicyVersion))
	}
	if activity.AllocationSource != "" && activity.AllocationSource != "legacy_independent" {
		report.Problems = append(report.Problems, "activity allocation source is not legacy_independent")
	}
	if activity.AllocationID != 0 {
		report.Problems = append(report.Problems, "activity is bound to a managed allocation")
	}
	cutover, err := s.legacyCutoverForActivity(ctx, s.db, activityID)
	if err != nil {
		return nil, err
	}
	report.Cutover = cutover
	if err := s.reportRedis(ctx, activityID, report); err != nil {
		return nil, err
	}
	if err := s.reportTickets(ctx, activity, report); err != nil {
		return nil, err
	}
	if err := s.reportOutbox(ctx, activityID, report); err != nil {
		return nil, err
	}
	// Kafka is read last, outside any SQL lock. When a cutover row already exists,
	// the live source identity must match the stored identity exactly; otherwise a
	// report could look drain-ready from a different group/topic.
	if source == nil {
		report.KafkaError = "no boundary source"
	} else {
		if report.Cutover != nil {
			if source.Topic() != report.Cutover.KafkaTopic || source.Group() != report.Cutover.KafkaGroup {
				report.KafkaError = fmt.Sprintf("boundary source %s/%s does not match stored cutover identity %s/%s",
					source.Topic(), source.Group(), report.Cutover.KafkaTopic, report.Cutover.KafkaGroup)
				report.Problems = append(report.Problems, "boundary source identity differs from the stored cutover record")
			}
		}
		boundary, kafkaErr := source.Snapshot(ctx)
		if kafkaErr != nil {
			report.KafkaError = kafkaErr.Error()
		} else {
			if boundary.Topic != "" && boundary.Topic != source.Topic() || boundary.Group != "" && boundary.Group != source.Group() {
				report.KafkaError = fmt.Sprintf("boundary snapshot %s/%s does not match the requested source %s/%s",
					boundary.Topic, boundary.Group, source.Topic(), source.Group())
				report.Problems = append(report.Problems, "boundary snapshot identity differs from the source")
			} else if report.Cutover != nil && (boundary.Topic != report.Cutover.KafkaTopic || boundary.Group != report.Cutover.KafkaGroup) {
				report.KafkaError = fmt.Sprintf("boundary snapshot %s/%s does not match stored cutover identity %s/%s",
					boundary.Topic, boundary.Group, report.Cutover.KafkaTopic, report.Cutover.KafkaGroup)
				report.Problems = append(report.Problems, "boundary snapshot identity differs from the stored cutover record")
			}
			if report.KafkaError == "" {
				report.Kafka = &boundary
			}
		}
	}
	report.DrainedReady = report.drainedReady()
	return report, nil
}

func (r *CutoverReport) drainedReady() bool {
	if r.Cutover == nil || r.Cutover.Phase != CutoverFrozenUnconfirmed {
		return false
	}
	if !r.RedisGateClosed || !r.RedisFrozen || r.PendingCount != 0 {
		return false
	}
	if r.OutboxPending != 0 || r.OutboxFailed != 0 {
		return false
	}
	// A missing/malformed unpaid order line is an ambiguous source observation: it
	// must block readiness even if the Kafka/outbox gates look clean.
	if r.MissingOrderItems != 0 {
		return false
	}
	if r.KafkaError != "" || r.Kafka == nil || !r.Kafka.Drained() {
		return false
	}
	return len(r.Problems) == 0
}

// reportRedis reads the legacy gate state and pending count. A wrong-typed key is
// a visible problem, never an inferred "closed" or "empty".
func (s *Store) reportRedis(ctx context.Context, activityID uint64, report *CutoverReport) error {
	rdb := s.cutoverRedis()
	if seckill.NilCmdable(rdb) {
		report.Problems = append(report.Problems, "redis not injected")
		return nil
	}
	metaType, err := rdb.Type(ctx, seckill.MetaKey(activityID)).Result()
	if err != nil {
		return err
	}
	switch metaType {
	case "none":
		// A never-warmed activity has no gate evidence. Its freeze is recorded, but
		// it can never be certified drained: that is a permanent visible block.
		report.Problems = append(report.Problems, "activity was never warmed; no closed gate evidence to drain")
	case "hash":
		report.RedisMetaPresent = true
		status, err := rdb.HGet(ctx, seckill.MetaKey(activityID), "status").Result()
		if errors.Is(err, redis.Nil) {
			report.Problems = append(report.Problems, "meta snapshot has no status field")
		} else if err != nil {
			return err
		} else {
			report.RedisGateClosed = status == "3"
			if !report.RedisGateClosed {
				report.Problems = append(report.Problems, "redis gate is not closed")
			}
		}
		frozen, err := rdb.HGet(ctx, seckill.MetaKey(activityID), "frozen").Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
		report.RedisFrozen = frozen == "1"
		if !report.RedisFrozen {
			// Every reported drain decision needs the permanent freeze marker; its
			// absence is visible whether or not a cutover row already exists.
			report.Problems = append(report.Problems, "redis freeze marker is absent")
		}
	default:
		report.Problems = append(report.Problems, "redis meta key has the wrong type")
	}
	pendingType, err := rdb.Type(ctx, seckill.PendingKey(activityID)).Result()
	if err != nil {
		return err
	}
	switch pendingType {
	case "none":
	case "hash":
		count, err := rdb.HLen(ctx, seckill.PendingKey(activityID)).Result()
		if err != nil {
			return err
		}
		report.PendingCount = count
		if count > 0 {
			report.Problems = append(report.Problems, fmt.Sprintf("%d pending reservations remain", count))
		}
	default:
		report.Problems = append(report.Problems, "redis pending key has the wrong type")
	}
	return nil
}

// reportTickets counts legacy tickets and proves every unpaid ticket has a
// matching mall order + single item (bounded keyset pages).
func (s *Store) reportTickets(ctx context.Context, activity *ActivityRow, report *CutoverReport) error {
	var after uint64
	seen := 0
	for {
		var page []SeckillOrderRow
		if err := s.db.WithContext(ctx).Where("activity_id=? AND id>?", activity.ID, after).Order("id ASC").Limit(cutoverPage).Find(&page).Error; err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, row := range page {
			seen++
			if seen > cutoverWalkBudget {
				report.Problems = append(report.Problems, "ticket walk budget exceeded")
				return nil
			}
			report.TicketCounts[row.Status]++
			if row.Status != SeckillQueued && row.Status != SeckillPendingPayment {
				continue
			}
			report.UnpaidLegacyTickets++
			complete, err := s.unpaidLegacyOrderComplete(ctx, row, activity.GoodsID)
			if err != nil {
				// A query failure is never reported as "0 incomplete".
				return err
			}
			if !complete {
				report.MissingOrderItems++
				report.Problems = append(report.Problems, fmt.Sprintf("activity %d voucher %s has no exact single matching kind3 order line", activity.ID, row.VoucherNo))
			}
		}
		after = page[len(page)-1].ID
		if len(page) < cutoverPage {
			return nil
		}
	}
}

// unpaidLegacyOrderComplete proves one unpaid legacy ticket maps to EXACTLY one
// kind3 mall order line with the ticket's tenant, the activity's goods, line_no 1
// and qty 1. It reads the order anchor and then counts ALL of that order's lines
// (not a filtered join), so a good line plus an extra bad line is still rejected.
func (s *Store) unpaidLegacyOrderComplete(ctx context.Context, ticket SeckillOrderRow, goodsID uint64) (bool, error) {
	var anchor struct {
		OrderID  uint64
		TenantID uint64
		Kind     int8
	}
	err := s.db.WithContext(ctx).Raw("SELECT id AS order_id,tenant_id,kind FROM mall_orders WHERE order_no=?", ticket.VoucherNo).Scan(&anchor).Error
	if err != nil {
		return false, err
	}
	if anchor.OrderID == 0 {
		return false, nil
	}
	if anchor.TenantID != ticket.TenantID || anchor.Kind != 3 {
		return false, nil
	}
	var lines []struct {
		OrderNo string
		LineNo  int32
		GoodsID uint64
		Qty     int32
	}
	// The projection stays order_id-bound and UNFILTERED on order_no: an extra line
	// must be visible so it can disqualify the ticket, never hidden by a WHERE.
	if err := s.db.WithContext(ctx).Raw("SELECT order_no,line_no,goods_id,qty FROM mall_order_items WHERE order_id=? ORDER BY line_no ASC LIMIT 2", anchor.OrderID).Scan(&lines).Error; err != nil {
		return false, err
	}
	if len(lines) != 1 {
		return false, nil
	}
	line := lines[0]
	// Bind the sole line to the ticket voucher: fulfillment looks the line up by
	// order_no+line_no, so an item reachable only through order_id would report
	// complete while the real fulfillment path finds nothing.
	return line.OrderNo == ticket.VoucherNo && line.LineNo == 1 && line.GoodsID == goodsID && line.Qty == 1, nil
}

// reportOutbox counts unfinished (pending 1 / failed 3) create, restock and
// compensation intents attributed to this activity. A row whose payload cannot be
// safely attributed fails the report closed instead of being dropped.
func (s *Store) reportOutbox(ctx context.Context, activityID uint64, report *CutoverReport) error {
	var after uint64
	seen := 0
	for {
		var page []OutboxRow
		if err := s.db.WithContext(ctx).Where("id>? AND status IN ?", after, []int8{1, 3}).Order("id ASC").Limit(cutoverPage).Find(&page).Error; err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, row := range page {
			seen++
			if seen > cutoverWalkBudget {
				report.Problems = append(report.Problems, "outbox walk budget exceeded")
				return nil
			}
			id, err := payloadActivity(row.Payload)
			if err != nil {
				// An unfinished row that cannot be attributed is a visible block; it is
				// still counted by its real status, never silently dropped.
				report.Problems = append(report.Problems, fmt.Sprintf("outbox %d cannot be safely attributed", row.ID))
				if row.Status == 1 {
					report.OutboxPending++
				} else {
					report.OutboxFailed++
				}
				continue
			}
			if id != activityID {
				continue
			}
			if row.Status == 1 {
				report.OutboxPending++
			} else {
				report.OutboxFailed++
			}
			kind := ""
			switch row.Kind {
			case OutboxCreateOrder:
				kind = "create_order"
			case OutboxRestock:
				kind = "restock"
			case OutboxCompensate:
				kind = "compensate"
			default:
				report.Problems = append(report.Problems, fmt.Sprintf("outbox %d has an unknown kind", row.ID))
			}
			if kind != "" {
				report.OutboxCounts[kind][row.Status]++
			}
		}
		after = page[len(page)-1].ID
		if len(page) < cutoverPage {
			return nil
		}
	}
}

// SetCutoverRedis injects the explicit legacy-cutover Redis dependency. It is a
// separate setter so the operator tool cannot accidentally reuse a managed
// promotion client it did not ownership-verify.
func (s *Store) SetCutoverRedis(rdb redis.Cmdable) { s.cutoverRedisClient = rdb }

// SetCutoverKafkaIdentity installs the configured original legacy consumer
// identity. It is a startup-only seam: it validates the exact legacy topic and a
// bounded group, and performs no I/O. Once installed it is immutable, so no
// per-call group guess can make freeze and confirm-drain disagree.
func (s *Store) SetCutoverKafkaIdentity(topic, group string) error {
	if topic != seckill.LegacyKafkaTopic {
		return fmt.Errorf("%w: topic %q is not the legacy topic", ErrLegacyCutoverNotReady, topic)
	}
	if err := seckill.ValidateLegacyKafkaGroup(group); err != nil {
		return err
	}
	if s.cutoverKafkaTopic != "" || s.cutoverKafkaGroup != "" {
		if s.cutoverKafkaTopic != topic || s.cutoverKafkaGroup != group {
			return fmt.Errorf("%w: cutover kafka identity is already installed", ErrLegacyCutoverNotReady)
		}
		return nil
	}
	s.cutoverKafkaTopic, s.cutoverKafkaGroup = topic, group
	return nil
}

// cutoverKafkaIdentity is the identity FreezeLegacy persists. When no startup
// identity was installed (legacy direct tests), it falls back to the established
// original topic/group so old behavior is preserved.
func (s *Store) cutoverKafkaIdentity() (string, string) {
	topic, group := s.cutoverKafkaTopic, s.cutoverKafkaGroup
	if topic == "" {
		topic = seckill.LegacyKafkaTopic
	}
	if group == "" {
		group = seckill.LegacyKafkaGroupDefault
	}
	return topic, group
}

// cutoverRedis is the legacy evidence Redis. The operator tool injects the exact
// private client it ownership-verified; a running service falls back to its own
// injected promotion Redis (the same physical legacy keyspace), so an in-flight
// pre-freeze event can still be proven after a freeze. Nil fails closed.
func (s *Store) cutoverRedis() redis.Cmdable {
	if s.cutoverRedisClient != nil {
		return s.cutoverRedisClient
	}
	return s.promotionRedis
}

// FreezeLegacy permanently freezes one legacy activity's ingress and persists the
// first cutover record. Lock order is goods -> legacy activity -> cutover. The
// Redis gate is closed atomically inside the transaction and the effective
// deadline D is sampled from the store clock AFTER the locks and the gate close,
// so D cannot be a stale pre-contention instant that strands accepted events.
// The `now` argument is an admission check only: it proves the caller supplied a
// sane instant, but it never becomes D.
func (s *Store) FreezeLegacy(ctx context.Context, activityID uint64, operator, reason string, now time.Time) (*LegacyCutoverRow, error) {
	if activityID == 0 || activityID > maxExactID {
		return nil, ErrLegacyCutoverNotReady
	}
	if !validAdminText(operator, 128) || !validAdminText(reason, 512) {
		return nil, ErrLegacyCutoverNotReady
	}
	if now.IsZero() || now.UnixMilli() <= 0 || now.UnixMilli() > mallsale.MaxEpochMS {
		return nil, ErrLegacyCutoverNotReady
	}
	rdb := s.cutoverRedis()
	if seckill.NilCmdable(rdb) {
		return nil, ErrLegacyCutoverNotReady
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	// Identity read without locks: only to learn the goods id for the goods-first
	// lock order. Every validated field is re-read under the locks below.
	identity, err := s.GetActivity(ctx, activityID)
	if err != nil {
		return nil, err
	}
	if identity == nil {
		return nil, ErrNotFound
	}
	var out *LegacyCutoverRow
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := mallsale.LockGoods(tx, []uint64{identity.GoodsID}); err != nil {
			return err
		}
		activity, err := lockActivity(tx, activityID)
		if err != nil {
			return err
		}
		if err := legacyFreezable(activity); err != nil {
			return err
		}
		// A cutover row already recorded: the first D, audit and Kafka identity are
		// immutable. A different configured identity is an explicit operational
		// refusal, never a silent rewrite of the stored group.
		existing, err := s.legacyCutoverForActivity(ctx, tx, activityID)
		if err != nil {
			return err
		}
		configuredTopic, configuredGroup := s.cutoverKafkaIdentity()
		if existing != nil {
			if existing.KafkaTopic != configuredTopic || existing.KafkaGroup != configuredGroup {
				return fmt.Errorf("%w: stored cutover kafka identity %s/%s differs from configured %s/%s",
					ErrLegacyCutoverNotReady, existing.KafkaTopic, existing.KafkaGroup, configuredTopic, configuredGroup)
			}
			out = existing
			return nil
		}
		owner, err := newCutoverOwner()
		if err != nil {
			return err
		}
		closed, metaPresent, err := seckill.FreezeLegacyGate(ctx, rdb, activityID, owner)
		if err != nil {
			return err
		}
		// D is sampled only now: after the locks and after the atomic gate close.
		frozenAt := s.managedNow()
		if frozenAt.IsZero() || frozenAt.UnixMilli() <= 0 || frozenAt.UnixMilli() > mallsale.MaxEpochMS {
			return ErrLegacyCutoverNotReady
		}
		d := activity.EndAt.UnixMilli()
		if frozenAt.UnixMilli() < d {
			d = frozenAt.UnixMilli()
		}
		if d <= 0 {
			return ErrLegacyCutoverNotReady
		}
		// SQL activity is ended only after the Redis gate is closed. A failed SQL
		// write leaves the gate closed and recoverable; it is never reopened.
		if err := tx.Model(&ActivityRow{}).Where("id = ?", activityID).Update("status", int8(3)).Error; err != nil {
			return err
		}
		row := LegacyCutoverRow{
			ActivityID:            activityID,
			GoodsID:               activity.GoodsID,
			OriginalPriceCent:     activity.PriceCent,
			OrdinaryPriceCent:     0,
			StartAtMs:             activity.StartAt.UnixMilli(),
			EndAtMs:               activity.EndAt.UnixMilli(),
			EffectiveDeadlineMs:   d,
			Phase:                 CutoverFrozenUnconfirmed,
			Confirmed:             0,
			MigrationAfterOrderID: 0,
			Operator:              operator,
			Reason:                reason,
			KafkaTopic:            configuredTopic,
			KafkaGroup:            configuredGroup,
			KafkaBoundaryRaw:      []byte(emptyBoundaryRaw),
			KafkaBoundaryJSON:     []byte(emptyBoundaryRaw),
			CreatedAtMs:           frozenAt.UnixMilli(),
			UpdatedAtMs:           frozenAt.UnixMilli(),
		}
		if err := tx.Create(&row).Error; err != nil {
			var duplicate *mysqldrv.MySQLError
			if errors.As(err, &duplicate) && duplicate.Number == 1062 {
				// A concurrent freeze committed first; its D/audit are authoritative.
				winner, readErr := s.legacyCutoverForActivity(ctx, tx, activityID)
				if readErr != nil {
					return readErr
				}
				if winner == nil {
					return err
				}
				out = winner
				return nil
			}
			return err
		}
		_ = closed
		_ = metaPresent
		out = &row
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// legacyFreezable rejects every activity the legacy freeze tool must never touch.
func legacyFreezable(a *ActivityRow) error {
	if a.PolicyVersion != 0 {
		return fmt.Errorf("%w: activity policy_version=%d is not legacy", ErrLegacyCutoverNotReady, a.PolicyVersion)
	}
	if a.PromotionState != 0 {
		return fmt.Errorf("%w: activity promotion_state=%d is not legacy", ErrLegacyCutoverNotReady, a.PromotionState)
	}
	if a.AllocationID != 0 {
		return fmt.Errorf("%w: activity is bound to a managed allocation", ErrLegacyCutoverNotReady)
	}
	if a.AllocationSource != "" && a.AllocationSource != "legacy_independent" {
		return fmt.Errorf("%w: activity allocation source %q is not legacy_independent", ErrLegacyCutoverNotReady, a.AllocationSource)
	}
	if a.StartAt.UnixMilli() <= 0 || a.EndAt.UnixMilli() <= a.StartAt.UnixMilli() {
		return fmt.Errorf("%w: activity window is invalid", ErrLegacyCutoverNotReady)
	}
	return nil
}

func newCutoverOwner() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// ConfirmLegacyDrain captures the exact per-partition Kafka drain proof. The
// broker snapshot is taken outside any SQL lock; a short transaction then
// revalidates the SQL/Redis frozen+drained preconditions and the immutable
// cutover record before saving the authoritative raw plus its JSON projection in
// the same statement. The first stored proof is never silently overwritten.
func (s *Store) ConfirmLegacyDrain(ctx context.Context, cutoverID uint64, source seckill.LegacyBoundarySource) (*LegacyCutoverRow, error) {
	if cutoverID == 0 || cutoverID > maxExactID {
		return nil, ErrLegacyCutoverNotReady
	}
	if source == nil {
		return nil, ErrLegacyCutoverNotReady
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	cutover, err := s.GetLegacyCutoverByID(ctx, cutoverID)
	if err != nil {
		return nil, err
	}
	if cutover == nil {
		return nil, ErrNotFound
	}
	if cutover.Phase != CutoverFrozenUnconfirmed || cutover.Confirmed != 0 {
		return nil, ErrLegacyCutoverNotReady
	}
	if source.Topic() != cutover.KafkaTopic || source.Group() != cutover.KafkaGroup {
		return nil, fmt.Errorf("%w: boundary source identity does not match the cutover record", ErrLegacyCutoverNotReady)
	}
	// Preconditions read before the broker call, so a broker RPC never runs while
	// holding a SQL lock.
	if err := s.requireLegacyDrained(ctx, s.db, cutover); err != nil {
		return nil, err
	}
	boundary, err := source.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if !boundary.Drained() {
		return nil, fmt.Errorf("%w: observed partitions are not fully committed", ErrLegacyCutoverNotReady)
	}
	raw, err := seckill.EncodeLegacyBoundary(boundary)
	if err != nil {
		return nil, err
	}
	var out *LegacyCutoverRow
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var locked LegacyCutoverRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, cutoverID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return err
		}
		if locked.ActivityID != cutover.ActivityID || locked.Phase != CutoverFrozenUnconfirmed || locked.Confirmed != 0 {
			return ErrLegacyCutoverNotReady
		}
		if locked.KafkaTopic != cutover.KafkaTopic || locked.KafkaGroup != cutover.KafkaGroup {
			return ErrLegacyCutoverNotReady
		}
		if err := s.requireLegacyDrained(ctx, tx, &locked); err != nil {
			return err
		}
		// A previously stored proof: an identical replay is stable, and any other
		// observation is blocked rather than overwriting the first evidence.
		if string(locked.KafkaBoundaryRaw) != emptyBoundaryRaw {
			if string(locked.KafkaBoundaryRaw) != string(raw) {
				return fmt.Errorf("%w: a different boundary is already recorded", ErrLegacyCutoverNotReady)
			}
			out = &locked
			return nil
		}
		updatedAt := s.managedNow()
		if updatedAt.IsZero() || updatedAt.UnixMilli() <= 0 {
			return ErrLegacyCutoverNotReady
		}
		result := tx.Model(&LegacyCutoverRow{}).Where("id=? AND phase=? AND confirmed=0 AND kafka_boundary_raw=?", cutoverID, CutoverFrozenUnconfirmed, emptyBoundaryRaw).
			Updates(map[string]any{"kafka_boundary_raw": raw, "kafka_boundary_json": raw, "updated_at_ms": updatedAt.UnixMilli()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrLegacyCutoverNotReady
		}
		var fresh LegacyCutoverRow
		if err := tx.First(&fresh, cutoverID).Error; err != nil {
			return err
		}
		out = &fresh
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// requireLegacyDrained proves the SQL/Redis preconditions for a drain proof: the
// gate is closed and frozen, Redis pending is zero, and no create/restock/
// compensation outbox row is unfinished.
func (s *Store) requireLegacyDrained(ctx context.Context, db *gorm.DB, cutover *LegacyCutoverRow) error {
	rdb := s.cutoverRedis()
	if seckill.NilCmdable(rdb) {
		return fmt.Errorf("%w: redis not injected", ErrLegacyCutoverNotReady)
	}
	metaType, err := rdb.Type(ctx, seckill.MetaKey(cutover.ActivityID)).Result()
	if err != nil {
		return err
	}
	if metaType == "none" {
		// A drain proof requires the closed+frozen gate evidence. A never-warmed
		// activity has no gate to close, so its freeze is recorded but it can never
		// be certified drained: nothing is inferred from a missing snapshot.
		return fmt.Errorf("%w: activity was never warmed; no closed gate evidence to drain", ErrLegacyCutoverNotReady)
	}
	if metaType != "hash" {
		return fmt.Errorf("%w: redis meta has the wrong type", ErrLegacyCutoverNotReady)
	}
	status, err := rdb.HGet(ctx, seckill.MetaKey(cutover.ActivityID), "status").Result()
	if err != nil {
		return err
	}
	frozen, err := rdb.HGet(ctx, seckill.MetaKey(cutover.ActivityID), "frozen").Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return err
	}
	if status != "3" || frozen != "1" {
		return fmt.Errorf("%w: redis gate is not closed/frozen", ErrLegacyCutoverNotReady)
	}
	pendingType, err := rdb.Type(ctx, seckill.PendingKey(cutover.ActivityID)).Result()
	if err != nil {
		return err
	}
	switch pendingType {
	case "none":
	case "hash":
		pending, err := rdb.HLen(ctx, seckill.PendingKey(cutover.ActivityID)).Result()
		if err != nil {
			return err
		}
		if pending != 0 {
			return fmt.Errorf("%w: %d pending reservations remain", ErrLegacyCutoverNotReady, pending)
		}
	default:
		return fmt.Errorf("%w: redis pending has the wrong type", ErrLegacyCutoverNotReady)
	}
	return s.requireNoUnfinishedOutbox(ctx, db, cutover.ActivityID)
}

// requireNoUnfinishedOutbox proves no create/restock/compensation row of the
// activity is still pending or failed. The outbox walk is the authoritative
// attribution, not a JSON COUNT join that would drop Redis-only or malformed rows.
func (s *Store) requireNoUnfinishedOutbox(ctx context.Context, db *gorm.DB, activityID uint64) error {
	unfinished, err := countUnfinishedOutboxFor(ctx, db, activityID)
	if err != nil {
		return err
	}
	if unfinished != 0 {
		return fmt.Errorf("%w: %d unfinished outbox rows remain", ErrLegacyCutoverNotReady, unfinished)
	}
	return nil
}

// countUnfinishedOutboxFor counts create/restock/compensation rows (status 1 or 3)
// attributed to one activity. An unattributable unfinished row fails closed.
func countUnfinishedOutboxFor(ctx context.Context, db *gorm.DB, activityID uint64) (int64, error) {
	var after uint64
	var count int64
	seen := 0
	for {
		var page []OutboxRow
		if err := db.WithContext(ctx).Where("id>? AND status IN ?", after, []int8{1, 3}).Order("id ASC").Limit(cutoverPage).Find(&page).Error; err != nil {
			return 0, err
		}
		if len(page) == 0 {
			return count, nil
		}
		for _, row := range page {
			seen++
			if seen > cutoverWalkBudget {
				return 0, fmt.Errorf("%w: outbox walk budget exceeded", ErrLegacyCutoverNotReady)
			}
			id, err := payloadActivity(row.Payload)
			if err != nil {
				return 0, fmt.Errorf("%w: outbox %d cannot be safely attributed", ErrLegacyCutoverNotReady, row.ID)
			}
			if id == activityID {
				count++
			}
		}
		after = page[len(page)-1].ID
		if len(page) < cutoverPage {
			return count, nil
		}
	}
}

// legacyCutoverAdmitsEvent decides whether an ended activity still accepts one
// genuinely pre-freeze legacy event. It requires the exact original Redis pending
// snapshot and buyer mark plus the activity's own immutable window/price, and it
// allows the legacy inclusive same-millisecond boundary (created_ms == D).
func (s *Store) legacyCutoverAdmitsEvent(ctx context.Context, tx *gorm.DB, activity *ActivityRow, ev seckill.OrderEvent) (bool, error) {
	cutover, err := s.legacyCutoverForActivity(ctx, tx, activity.ID)
	if err != nil {
		return false, err
	}
	if cutover == nil {
		return false, nil
	}
	if ev.PolicyVersion != 0 || ev.StartAtMs != 0 || ev.EndAtMs != 0 {
		return false, nil
	}
	if ev.ActivityID != activity.ID || ev.GoodsID != activity.GoodsID || ev.PriceCent != activity.PriceCent {
		return false, nil
	}
	start, end, d := activity.StartAt.UnixMilli(), activity.EndAt.UnixMilli(), cutover.EffectiveDeadlineMs
	if d <= 0 || d > end {
		return false, ErrLegacyCutoverNotReady
	}
	// The legacy buy window was inclusive of end_at; the frozen boundary keeps
	// that acceptance for events created at exactly D.
	if ev.CreatedAtMs < start || ev.CreatedAtMs > d {
		return false, nil
	}
	rdb := s.cutoverRedis()
	if seckill.NilCmdable(rdb) {
		return false, ErrLegacyCutoverNotReady
	}
	raw, err := rdb.HGet(ctx, seckill.PendingKey(activity.ID), ev.Voucher).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	pending, err := DecodeOrderEvent([]byte(raw))
	if err != nil {
		return false, ErrInvalidEvent
	}
	if pending != ev {
		return false, ErrVoucherConflict
	}
	owner, err := rdb.HGet(ctx, seckill.BuyerKey(activity.ID), fmt.Sprint(ev.TenantID)).Result()
	if errors.Is(err, redis.Nil) || (err == nil && owner != ev.Voucher) {
		return false, ErrVoucherConflict
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// persistLegacyFrozenTicket inserts the ticket, increments the activity counter
// once and enqueues the create intent in the caller's transaction.
func (s *Store) persistLegacyFrozenTicket(ctx context.Context, tx *gorm.DB, ev seckill.OrderEvent, payload []byte, now time.Time) error {
	row := SeckillOrderRow{VoucherNo: ev.Voucher, ActivityID: ev.ActivityID, TenantID: ev.TenantID, Status: SeckillPendingPayment, CreatedAt: time.UnixMilli(ev.CreatedAtMs), UpdatedAt: now}
	if err := tx.Create(&row).Error; err != nil {
		return err
	}
	counter := tx.Exec("UPDATE seckill_activities SET sold_stock=sold_stock+1 WHERE id=? AND sold_stock>=0 AND sold_stock<total_stock", ev.ActivityID)
	if counter.Error != nil {
		return counter.Error
	}
	if counter.RowsAffected != 1 {
		return ErrStockCeiling
	}
	return s.EnqueueOutboxTx(ctx, tx, ev.Voucher, OutboxCreateOrder, payload, now)
}
