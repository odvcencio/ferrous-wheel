package ops

import (
	"bytes"
	"strings"
	"testing"
)

func TestStepVarsAndHelpers(t *testing.T) {
	t.Setenv("FW_EUS_VARS", `{"env":"prod","count":7,"enabled":true,"nested":{"k":"v"}}`)
	t.Setenv("FW_EUS_INPUT", "hello-input")
	t.Setenv("FW_VAR_FALLBACK_KEY", "42")
	t.Setenv("FW_VAR_FLAG_OK", "true")
	t.Setenv("FW_VAR_LABEL", "release-1")

	vars, err := StepVars()
	if err != nil {
		t.Fatalf("StepVars: %v", err)
	}
	if vars["env"] != "prod" {
		t.Fatalf("vars[env] = %v, want prod", vars["env"])
	}

	type typedVars struct {
		Env     string `json:"env"`
		Count   int    `json:"count"`
		Enabled bool   `json:"enabled"`
	}
	got, err := DecodeStepVars[typedVars]()
	if err != nil {
		t.Fatalf("DecodeStepVars: %v", err)
	}
	if got.Env != "prod" || got.Count != 7 || !got.Enabled {
		t.Fatalf("DecodeStepVars = %+v", got)
	}

	if s := StepString("env"); s != "prod" {
		t.Fatalf("StepString(env) = %q, want prod", s)
	}
	if s := StepString("label"); s != "release-1" {
		t.Fatalf("StepString(label) = %q, want release-1", s)
	}
	if n, ok := StepInt("count"); !ok || n != 7 {
		t.Fatalf("StepInt(count) = (%d, %v), want (7, true)", n, ok)
	}
	if n, ok := StepInt("fallback-key"); !ok || n != 42 {
		t.Fatalf("StepInt(fallback-key) = (%d, %v), want (42, true)", n, ok)
	}
	if b, ok := StepBool("enabled"); !ok || !b {
		t.Fatalf("StepBool(enabled) = (%v, %v), want (true, true)", b, ok)
	}
	if b, ok := StepBool("flag_ok"); !ok || !b {
		t.Fatalf("StepBool(flag_ok) = (%v, %v), want (true, true)", b, ok)
	}
	if in := StepInput(); in != "hello-input" {
		t.Fatalf("StepInput() = %q, want hello-input", in)
	}
}

func TestStepVarsEmptyAndEmit(t *testing.T) {
	t.Setenv("FW_EUS_VARS", "")
	vars, err := StepVars()
	if err != nil || len(vars) != 0 {
		t.Fatalf("empty StepVars = (%v, %v), want empty map", vars, err)
	}
	var buf bytes.Buffer
	if err := StepEmitTo(&buf, map[string]any{"ok": true, "n": 3}); err != nil {
		t.Fatalf("StepEmitTo: %v", err)
	}
	if !strings.HasSuffix(buf.String(), "\n") || !strings.Contains(buf.String(), `"ok":true`) {
		t.Fatalf("StepEmitTo wrote %q", buf.String())
	}
}
