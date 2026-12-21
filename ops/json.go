package ops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// JSONPointer returns the value at an RFC 6901 JSON pointer. An empty pointer
// selects the full document. It rejects trailing JSON, missing values, and
// invalid array indexes. RawMessage preserves large integer values.
func JSONPointer(data []byte, pointer string) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var current json.RawMessage
	if err := decoder.Decode(&current); err != nil {
		return nil, fmt.Errorf("ops: decode JSON: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, errors.New("ops: JSON has a second value")
		}
		return nil, fmt.Errorf("ops: trailing JSON: %w", err)
	}
	if pointer == "" {
		return current, nil
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, errors.New("ops: JSON pointer must start with /")
	}
	for _, part := range strings.Split(pointer[1:], "/") {
		key, err := unescapePointerToken(part)
		if err != nil {
			return nil, err
		}
		trimmed := bytes.TrimSpace(current)
		if len(trimmed) == 0 {
			return nil, errors.New("ops: empty JSON value")
		}
		switch trimmed[0] {
		case '{':
			var object map[string]json.RawMessage
			if err := json.Unmarshal(current, &object); err != nil {
				return nil, err
			}
			value, exists := object[key]
			if !exists {
				return nil, fmt.Errorf("ops: JSON pointer key %q does not exist", key)
			}
			current = value
		case '[':
			var array []json.RawMessage
			if err := json.Unmarshal(current, &array); err != nil {
				return nil, err
			}
			if key == "" || (len(key) > 1 && key[0] == '0') || key[0] < '0' || key[0] > '9' {
				return nil, fmt.Errorf("ops: invalid JSON array index %q", key)
			}
			index, err := strconv.Atoi(key)
			if err != nil || index < 0 || index >= len(array) {
				return nil, fmt.Errorf("ops: JSON array index %q is out of range", key)
			}
			current = array[index]
		default:
			return nil, fmt.Errorf("ops: JSON pointer cannot traverse scalar at %q", key)
		}
	}
	return current, nil
}

// DecodeJSONAt decodes the value at a JSON pointer into a Go type.
func DecodeJSONAt[T any](data []byte, pointer string) (T, error) {
	var value T
	raw, err := JSONPointer(data, pointer)
	if err != nil {
		return value, err
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return value, fmt.Errorf("ops: decode selected JSON: %w", err)
	}
	return value, nil
}

func unescapePointerToken(token string) (string, error) {
	var result strings.Builder
	for i := 0; i < len(token); i++ {
		if token[i] != '~' {
			result.WriteByte(token[i])
			continue
		}
		if i+1 == len(token) {
			return "", errors.New("ops: JSON pointer has an incomplete escape")
		}
		i++
		switch token[i] {
		case '0':
			result.WriteByte('~')
		case '1':
			result.WriteByte('/')
		default:
			return "", fmt.Errorf("ops: JSON pointer has invalid escape ~%c", token[i])
		}
	}
	return result.String(), nil
}

// Dig traverses nested map[string]any and []any structures by string keys and
// integer indices. When v is []byte or json.RawMessage, it is unmarshaled first.
func Dig(v any, path ...any) (any, bool) {
	switch raw := v.(type) {
	case []byte:
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, false
		}
		v = decoded
	case json.RawMessage:
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, false
		}
		v = decoded
	}

	cur := v
	for _, seg := range path {
		switch node := cur.(type) {
		case map[string]any:
			key, ok := seg.(string)
			if !ok {
				return nil, false
			}
			next, exists := node[key]
			if !exists {
				return nil, false
			}
			cur = next
		case []any:
			idx, ok := digSliceIndex(seg)
			if !ok || idx < 0 || idx >= len(node) {
				return nil, false
			}
			cur = node[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

func digSliceIndex(seg any) (int, bool) {
	switch v := seg.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case uint:
		if uint(int(v)) != v || int(v) < 0 {
			return 0, false
		}
		return int(v), true
	case int32:
		return int(v), true
	case uint64:
		if uint64(int(v)) != v || int(v) < 0 {
			return 0, false
		}
		return int(v), true
	case json.Number:
		n, err := strconv.Atoi(string(v))
		return n, err == nil
	default:
		return 0, false
	}
}

// DigString extracts a string value at path, or "" if missing or not a string.
func DigString(v any, path ...any) string { s, _ := DigStringOK(v, path...); return s }

// DigStringOK extracts a string value and reports whether it was present.
func DigStringOK(v any, path ...any) (string, bool) {
	val, ok := Dig(v, path...)
	if !ok {
		return "", false
	}
	s, ok := val.(string)
	return s, ok
}

// DigInt extracts an integer at path (handling JSON float64, int, int64, uint).
func DigInt(v any, path ...any) (int, bool) {
	val, ok := Dig(v, path...)
	if !ok {
		return 0, false
	}
	switch n := val.(type) {
	case float64:
		if float64(int(n)) != n {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	case uint:
		if uint(int(n)) != n || int(n) < 0 {
			return 0, false
		}
		return int(n), true
	case int32:
		return int(n), true
	case uint64:
		if uint64(int(n)) != n || int(n) < 0 {
			return 0, false
		}
		return int(n), true
	case json.Number:
		value, err := strconv.Atoi(string(n))
		return value, err == nil
	default:
		return 0, false
	}
}

// DigBool extracts a boolean at path.
func DigBool(v any, path ...any) (bool, bool) {
	val, ok := Dig(v, path...)
	if !ok {
		return false, false
	}
	b, ok := val.(bool)
	return b, ok
}

// DigSlice extracts a []any slice at path.
func DigSlice(v any, path ...any) ([]any, bool) {
	val, ok := Dig(v, path...)
	if !ok {
		return nil, false
	}
	s, ok := val.([]any)
	return s, ok
}

// DigMap extracts a map[string]any object at path.
func DigMap(v any, path ...any) (map[string]any, bool) {
	val, ok := Dig(v, path...)
	if !ok {
		return nil, false
	}
	m, ok := val.(map[string]any)
	return m, ok
}
