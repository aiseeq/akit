package transcript

import (
	"encoding/json"
	"fmt"
)

// Object is a JSON object whose fields may have different shapes across transcript versions.
type Object map[string]json.RawMessage

// ParseObject reads an object, treating missing and non-object values as empty.
func ParseObject(raw json.RawMessage) (Object, error) {
	fields := Object{}
	if len(raw) == 0 || raw[0] != '{' {
		return fields, nil
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("transcript object: %w", err)
	}
	return fields, nil
}

// String returns a string field, or an empty string when it has another shape.
func (o Object) String(key string) string {
	var value string
	if json.Unmarshal(o[key], &value) != nil {
		return ""
	}
	return value
}

// Int64 returns an integer field, or zero when it has another shape.
func (o Object) Int64(key string) int64 {
	var value int64
	if json.Unmarshal(o[key], &value) != nil {
		return 0
	}
	return value
}

// Float64 returns a number field, or zero when it has another shape.
func (o Object) Float64(key string) float64 {
	var value float64
	if json.Unmarshal(o[key], &value) != nil {
		return 0
	}
	return value
}

// Bool returns a boolean field, or false when it has another shape.
func (o Object) Bool(key string) bool {
	var value bool
	return json.Unmarshal(o[key], &value) == nil && value
}
