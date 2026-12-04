package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ValidateMQSchema is read-only. Operators must apply the reviewed migration
// separately; legacy startup deliberately never calls this validator.
func (s *Store) ValidateMQSchema(ctx context.Context) error {
	required := map[string]string{
		"fulfillment_tasks":    "generation=bigint unsigned lease_owner=varchar(64) lease_until=bigint effect_state=tinyint dependency_attempts=bigint unsigned execution_payload=longblob",
		"mall_message_outbox":  "id=bigint unsigned event_id=varchar(128) topic=varchar(127) event_type=varchar(64) schema_version=int unsigned aggregate_id=varchar(128) aggregate_version=bigint unsigned occurred_at_ms=bigint payload_raw=longblob payload=json deliver_at=bigint next_run_at=bigint status=tinyint attempt_count=bigint unsigned lease_owner=varchar(64) lease_until=bigint generation=bigint unsigned last_error=varchar(512) created_at=bigint updated_at=bigint",
		"mall_deadline_tasks":  "id=bigint unsigned order_no=varchar(21) task_type=varchar(64) version=bigint unsigned due_at=bigint next_run_at=bigint status=tinyint attempt_count=bigint unsigned lease_owner=varchar(64) lease_until=bigint generation=bigint unsigned last_error=varchar(512) created_at=bigint updated_at=bigint",
		"mall_failed_messages": "id=bigint unsigned source=varchar(127) message_id=varchar(128) body=longblob status=tinyint generation=bigint unsigned last_error=varchar(512) created_at=bigint updated_at=bigint",
		"mall_task_audits":     "id=bigint unsigned source=varchar(127) message_id=varchar(128) from_generation=bigint unsigned to_generation=bigint unsigned operator=varchar(128) reason=varchar(512) error=varchar(512) created_at=bigint",
	}
	asciiCols := map[string]string{
		"fulfillment_tasks":    "lease_owner",
		"mall_message_outbox":  "event_id topic event_type aggregate_id lease_owner",
		"mall_deadline_tasks":  "order_no task_type lease_owner",
		"mall_failed_messages": "source message_id",
		"mall_task_audits":     "source message_id",
	}
	for table, spec := range required {
		var cols []struct {
			ColumnName       string
			ColumnType       string
			IsNullable       string
			CharacterSetName string
			CollationName    string
			ColumnDefault    *string
			Extra            string
		}
		if err := s.db.WithContext(ctx).Raw("SELECT column_name,column_type,is_nullable,COALESCE(character_set_name,'') character_set_name,COALESCE(collation_name,'') collation_name,column_default,extra FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name=?", table).Scan(&cols).Error; err != nil {
			return err
		}
		found := make(map[string]int, len(cols))
		for i, c := range cols {
			found[c.ColumnName] = i
		}
		// Tokens following '=' contain a type, including its unsigned modifier.
		fields := strings.Fields(spec)
		for i := 0; i < len(fields); i++ {
			name, want, _ := strings.Cut(fields[i], "=")
			if i+1 < len(fields) && fields[i+1] == "unsigned" {
				want += " unsigned"
				i++
			}
			at, ok := found[name]
			if !ok {
				return fmt.Errorf("MQ schema missing %s.%s", table, name)
			}
			c := cols[at]
			if c.ColumnType != want || c.IsNullable != "NO" {
				return fmt.Errorf("MQ schema incompatible %s.%s", table, name)
			}
			if strings.Contains(" "+asciiCols[table]+" ", " "+name+" ") && (c.CharacterSetName != "ascii" || c.CollationName != "ascii_bin") {
				return fmt.Errorf("MQ schema non-ASCII identity %s.%s", table, name)
			}
			if table == "fulfillment_tasks" {
				if name == "execution_payload" {
					if c.ColumnDefault == nil || !strings.Contains(c.Extra, "DEFAULT_GENERATED") {
						return errors.New("MQ schema execution payload default missing")
					}
				} else {
					def := "0"
					if name == "lease_owner" {
						def = ""
					}
					if c.ColumnDefault == nil || *c.ColumnDefault != def {
						return fmt.Errorf("MQ schema incompatible default %s", name)
					}
				}
			}
		}
		var engine string
		if err := s.db.WithContext(ctx).Raw("SELECT engine FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=?", table).Scan(&engine).Error; err != nil {
			return err
		}
		if engine != "InnoDB" {
			return errors.New("MQ schema requires InnoDB")
		}
	}
	indexes := map[string]map[string]string{
		"fulfillment_tasks":    {"idx_lease_generation": "lease_until,generation", "uk_order_line": "order_no,line_no"},
		"mall_message_outbox":  {"PRIMARY": "id", "uk_event_id": "event_id", "idx_status_next": "status,next_run_at,id", "idx_status_delivery": "status,deliver_at,id", "idx_lease_generation": "lease_until,generation"},
		"mall_deadline_tasks":  {"PRIMARY": "id", "uk_order_type_version": "order_no,task_type,version", "idx_status_due": "status,due_at,next_run_at,id", "idx_lease_generation": "lease_until,generation"},
		"mall_failed_messages": {"PRIMARY": "id", "uk_source_message": "source,message_id", "idx_status_id": "status,id"},
		"mall_task_audits":     {"PRIMARY": "id", "idx_source_message": "source,message_id,id"},
	}
	for table, expected := range indexes {
		var rows []struct {
			IndexName string
			Columns   string
			NonUnique int
			Partial   int
		}
		err := s.db.WithContext(ctx).Raw("SELECT index_name,GROUP_CONCAT(column_name ORDER BY seq_in_index SEPARATOR ',') AS columns,MAX(non_unique) non_unique,SUM(sub_part IS NOT NULL) partial FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name=? GROUP BY index_name", table).Scan(&rows).Error
		if err != nil {
			return err
		}
		found := map[string]string{}
		for _, r := range rows {
			if r.Partial == 0 && ((r.IndexName != "PRIMARY" && !strings.HasPrefix(r.IndexName, "uk_")) || r.NonUnique == 0) {
				found[r.IndexName] = r.Columns
			}
		}
		for name, columns := range expected {
			if found[name] != columns {
				return fmt.Errorf("MQ schema missing/incompatible index %s.%s", table, name)
			}
		}
	}
	return nil
}
