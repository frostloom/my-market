package a2a

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

var supportedSchemaTypes = map[string]bool{
	"object":  true,
	"array":   true,
	"string":  true,
	"boolean": true,
	"number":  true,
	"integer": true,
}

var supportedSchemaKeywords = map[string]bool{
	"type":                 true,
	"required":             true,
	"properties":           true,
	"additionalProperties": true,
	"enum":                 true,
	"minLength":            true,
	"maxLength":            true,
	"items":                true,
}

// ValidateObject validates raw JSON against the supported JSON Schema subset.
// Unsupported keywords or malformed schemas are rejected (fail closed).
func ValidateObject(schema map[string]any, raw json.RawMessage) error {
	if err := validateSchema(schema, "$"); err != nil {
		return err
	}
	value, err := decodeJSONValue(raw)
	if err != nil {
		return err
	}
	return validateJSONValue(schema, value, "$")
}

// ValidateCard checks the agent card protocol version, identity and skill schemas.
func ValidateCard(card AgentCard) error {
	if card.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("a2a: protocol_version must be %q", ProtocolVersion)
	}
	if strings.TrimSpace(card.ID) == "" {
		return errors.New("a2a: agent card id is required")
	}
	if len(card.Skills) == 0 {
		return errors.New("a2a: agent card must define at least one skill")
	}
	for i, skill := range card.Skills {
		if strings.TrimSpace(skill.ID) == "" {
			return fmt.Errorf("a2a: skills[%d].id is required", i)
		}
		if err := validateSchema(skill.InputSchema, fmt.Sprintf("skills[%d].input_schema", i)); err != nil {
			return fmt.Errorf("a2a: skill %q: %w", skill.ID, err)
		}
		if err := validateSchema(skill.OutputSchema, fmt.Sprintf("skills[%d].output_schema", i)); err != nil {
			return fmt.Errorf("a2a: skill %q: %w", skill.ID, err)
		}
	}
	return nil
}

func validateSchema(schema map[string]any, path string) error {
	if len(schema) == 0 {
		return fmt.Errorf("a2a: %s: schema must not be empty", path)
	}
	for key, value := range schema {
		if !supportedSchemaKeywords[key] {
			return fmt.Errorf("a2a: %s: unsupported schema keyword %q", path, key)
		}
		switch key {
		case "type":
			typ, ok := value.(string)
			if !ok || !supportedSchemaTypes[typ] {
				return fmt.Errorf("a2a: %s.type: unsupported type %v", path, value)
			}
		case "required":
			if _, ok := stringList(value); !ok {
				return fmt.Errorf("a2a: %s.required: must be a list of strings", path)
			}
		case "properties":
			props, ok := schemaPropertyMap(value)
			if !ok {
				return fmt.Errorf("a2a: %s.properties: must be an object of schemas", path)
			}
			for name, prop := range props {
				propSchema, ok := asSchemaMap(prop)
				if !ok {
					return fmt.Errorf("a2a: %s.properties.%s: must be a schema object", path, name)
				}
				if err := validateSchema(propSchema, path+".properties."+name); err != nil {
					return err
				}
			}
		case "additionalProperties":
			if _, ok := value.(bool); !ok {
				return fmt.Errorf("a2a: %s.additionalProperties: must be a boolean", path)
			}
		case "enum":
			if _, ok := anyList(value); !ok {
				return fmt.Errorf("a2a: %s.enum: must be a list", path)
			}
		case "minLength", "maxLength":
			if _, ok := schemaNonNegativeInt(value); !ok {
				return fmt.Errorf("a2a: %s.%s: must be a non-negative integer", path, key)
			}
		case "items":
			itemSchema, ok := asSchemaMap(value)
			if !ok {
				return fmt.Errorf("a2a: %s.items: must be a schema object", path)
			}
			if err := validateSchema(itemSchema, path+".items"); err != nil {
				return err
			}
		}
	}
	if minValue, ok := schema["minLength"]; ok {
		if maxValue, ok := schema["maxLength"]; ok {
			minLen, _ := schemaNonNegativeInt(minValue)
			maxLen, _ := schemaNonNegativeInt(maxValue)
			if minLen > maxLen {
				return fmt.Errorf("a2a: %s: minLength %d exceeds maxLength %d", path, minLen, maxLen)
			}
		}
	}
	return nil
}

func validateJSONValue(schema map[string]any, value any, path string) error {
	if typeValue, ok := schema["type"]; ok {
		typ, _ := typeValue.(string)
		if err := checkJSONType(typ, value); err != nil {
			return fmt.Errorf("a2a: %s: %w", path, err)
		}
	}
	if enumValue, ok := schema["enum"]; ok {
		options, _ := anyList(enumValue)
		normalized := normalizeJSONValue(value)
		matched := false
		for _, option := range options {
			if reflect.DeepEqual(normalized, normalizeJSONValue(option)) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("a2a: %s: value is not one of the allowed enum values", path)
		}
	}

	switch v := value.(type) {
	case map[string]any:
		if requiredValue, ok := schema["required"]; ok {
			required, _ := stringList(requiredValue)
			for _, key := range required {
				if _, exists := v[key]; !exists {
					return fmt.Errorf("a2a: %s: missing required property %q", path, key)
				}
			}
		}
		props := map[string]any{}
		if propsValue, ok := schema["properties"]; ok {
			props, _ = schemaPropertyMap(propsValue)
		}
		if additionalValue, ok := schema["additionalProperties"]; ok {
			if additional, ok := additionalValue.(bool); ok && !additional {
				for key := range v {
					if _, defined := props[key]; !defined {
						return fmt.Errorf("a2a: %s: unknown property %q", path, key)
					}
				}
			}
		}
		for key, propValue := range props {
			child, exists := v[key]
			if !exists {
				continue
			}
			propSchema, ok := asSchemaMap(propValue)
			if !ok {
				return fmt.Errorf("a2a: %s.properties.%s: must be a schema object", path, key)
			}
			if err := validateJSONValue(propSchema, child, path+"."+key); err != nil {
				return err
			}
		}
	case []any:
		if itemsValue, ok := schema["items"]; ok {
			itemSchema, ok := asSchemaMap(itemsValue)
			if !ok {
				return fmt.Errorf("a2a: %s.items: must be a schema object", path)
			}
			for i, item := range v {
				if err := validateJSONValue(itemSchema, item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	case string:
		length := utf8.RuneCountInString(v)
		if minValue, ok := schema["minLength"]; ok {
			minLen, _ := schemaNonNegativeInt(minValue)
			if length < minLen {
				return fmt.Errorf("a2a: %s: string length %d is less than minLength %d", path, length, minLen)
			}
		}
		if maxValue, ok := schema["maxLength"]; ok {
			maxLen, _ := schemaNonNegativeInt(maxValue)
			if length > maxLen {
				return fmt.Errorf("a2a: %s: string length %d exceeds maxLength %d", path, length, maxLen)
			}
		}
	}
	return nil
}

func checkJSONType(typ string, value any) error {
	switch typ {
	case "object":
		if _, ok := value.(map[string]any); !ok {
			return errors.New("expected object")
		}
	case "array":
		if _, ok := value.([]any); !ok {
			return errors.New("expected array")
		}
	case "string":
		if _, ok := value.(string); !ok {
			return errors.New("expected string")
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return errors.New("expected boolean")
		}
	case "number":
		if _, ok := jsonNumberFloat(value); !ok {
			return errors.New("expected number")
		}
	case "integer":
		if !isJSONInteger(value) {
			return errors.New("expected integer")
		}
	default:
		return fmt.Errorf("unsupported type %q", typ)
	}
	return nil
}

func decodeStrictJSON(raw []byte, out any) error {
	return decodeStrictJSONReader(bytes.NewReader(raw), out)
}

func decodeStrictJSONReader(r io.Reader, out any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing JSON value")
		}
		return err
	}
	return nil
}

func decodeJSONValue(raw json.RawMessage) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("a2a: empty JSON value")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, fmt.Errorf("a2a: invalid JSON: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("a2a: trailing data after JSON value")
	}
	return value, nil
}

func asSchemaMap(value any) (map[string]any, bool) {
	switch schema := value.(type) {
	case map[string]any:
		return schema, true
	case map[string]map[string]any:
		converted := make(map[string]any, len(schema))
		for key, prop := range schema {
			converted[key] = prop
		}
		return converted, true
	default:
		return nil, false
	}
}

func schemaPropertyMap(value any) (map[string]any, bool) {
	switch props := value.(type) {
	case map[string]any:
		return props, true
	case map[string]map[string]any:
		converted := make(map[string]any, len(props))
		for name, prop := range props {
			converted[name] = prop
		}
		return converted, true
	default:
		return nil, false
	}
}

func stringList(value any) ([]string, bool) {
	switch list := value.(type) {
	case []string:
		return list, true
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func anyList(value any) ([]any, bool) {
	switch list := value.(type) {
	case []any:
		return list, true
	case []string:
		out := make([]any, len(list))
		for i, item := range list {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}

func schemaNonNegativeInt(value any) (int, bool) {
	switch n := value.(type) {
	case int:
		return n, n >= 0
	case int32:
		return int(n), n >= 0
	case int64:
		return int(n), n >= 0
	case float64:
		if n < 0 || math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || n > math.MaxInt32 {
			return 0, false
		}
		return int(n), true
	case json.Number:
		if i, err := strconv.ParseInt(n.String(), 10, 64); err == nil {
			if i < 0 || i > math.MaxInt32 {
				return 0, false
			}
			return int(i), true
		}
		if f, err := n.Float64(); err == nil && f >= 0 && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f && f <= math.MaxInt32 {
			return int(f), true
		}
		return 0, false
	default:
		return 0, false
	}
}

func jsonNumberFloat(value any) (float64, bool) {
	switch n := value.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

func isJSONInteger(value any) bool {
	switch n := value.(type) {
	case json.Number:
		text := n.String()
		if _, err := strconv.ParseInt(text, 10, 64); err == nil {
			return true
		}
		f, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
		return math.Trunc(f) == f
	case float64:
		return !math.IsNaN(n) && !math.IsInf(n, 0) && math.Trunc(n) == n
	case int, int32, int64:
		return true
	default:
		return false
	}
}

func normalizeJSONValue(value any) any {
	switch v := value.(type) {
	case json.Number:
		if f, err := v.Float64(); err == nil {
			return f
		}
		return v.String()
	case float64, string, bool, nil:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int32:
		return float64(v)
	case int64:
		return float64(v)
	case uint:
		return float64(v)
	case uint64:
		return float64(v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = normalizeJSONValue(item)
		}
		return out
	case []string:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = normalizeJSONValue(item)
		}
		return out
	default:
		return v
	}
}
