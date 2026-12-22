package ops

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// StepVars decodes the JSON object passed in FW_EUS_VARS by the Eusocia adapter.
// When FW_EUS_VARS is unset or empty, it returns an empty non-nil map.
func StepVars() (map[string]any, error) {
	raw := strings.TrimSpace(os.Getenv("FW_EUS_VARS"))
	if raw == "" {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("ops: decode FW_EUS_VARS: %w", err)
	}
	if out == nil {
		return map[string]any{}, nil
	}
	return out, nil
}

// DecodeStepVars decodes FW_EUS_VARS JSON directly into a typed value T.
// When FW_EUS_VARS is unset or empty, it returns the zero value of T and a nil error.
func DecodeStepVars[T any]() (T, error) {
	var zero T
	raw := strings.TrimSpace(os.Getenv("FW_EUS_VARS"))
	if raw == "" {
		return zero, nil
	}
	var out T
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return zero, fmt.Errorf("ops: decode FW_EUS_VARS: %w", err)
	}
	return out, nil
}

func stepVarEnvKey(key string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(key) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "FW_VAR_VALUE"
	}
	return "FW_VAR_" + b.String()
}

// StepString reads key from FW_EUS_VARS (formatting scalars as strings) and falls
// back to the FW_VAR_<UPPER_KEY> environment variable.
func StepString(key string) string {
	if vars, err := StepVars(); err == nil {
		if v, ok := vars[key]; ok && v != nil {
			switch x := v.(type) {
			case string:
				return x
			case bool:
				return strconv.FormatBool(x)
			case float64:
				return strconv.FormatFloat(x, 'g', -1, 64)
			default:
				if data, merr := json.Marshal(x); merr == nil {
					return string(data)
				}
				return fmt.Sprint(x)
			}
		}
	}
	return os.Getenv(stepVarEnvKey(key))
}

// StepInt reads an integer value for key from FW_EUS_VARS or parses FW_VAR_<UPPER_KEY>.
func StepInt(key string) (int, bool) {
	if vars, err := StepVars(); err == nil {
		if v, ok := vars[key]; ok && v != nil {
			switch x := v.(type) {
			case float64:
				if x == float64(int(x)) {
					return int(x), true
				}
			case string:
				if n, perr := strconv.Atoi(strings.TrimSpace(x)); perr == nil {
					return n, true
				}
			case json.Number:
				if n, perr := x.Int64(); perr == nil {
					return int(n), true
				}
			}
		}
	}
	if raw := strings.TrimSpace(os.Getenv(stepVarEnvKey(key))); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			return n, true
		}
	}
	return 0, false
}

// StepBool reads a boolean value for key from FW_EUS_VARS or parses FW_VAR_<UPPER_KEY>.
func StepBool(key string) (bool, bool) {
	if vars, err := StepVars(); err == nil {
		if v, ok := vars[key]; ok && v != nil {
			switch x := v.(type) {
			case bool:
				return x, true
			case string:
				if b, perr := strconv.ParseBool(strings.TrimSpace(x)); perr == nil {
					return b, true
				}
			}
		}
	}
	if raw := strings.TrimSpace(os.Getenv(stepVarEnvKey(key))); raw != "" {
		if b, err := strconv.ParseBool(raw); err == nil {
			return b, true
		}
	}
	return false, false
}

// StepInput returns the FW_EUS_INPUT payload passed to this pipeline step.
func StepInput() string {
	return os.Getenv("FW_EUS_INPUT")
}

// StepEmit writes v as compact JSON followed by a newline to os.Stdout.
func StepEmit(v any) error {
	return StepEmitTo(os.Stdout, v)
}

// StepEmitTo writes v as compact JSON followed by a newline to w.
func StepEmitTo(w io.Writer, v any) error {
	if w == nil {
		return fmt.Errorf("ops: StepEmitTo: nil writer")
	}
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("ops: marshal step output: %w", err)
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}
