//go:build js && wasm

package main

import (
	"encoding/json"
	"fmt"
	"syscall/js"

	ferrouswheel "m31labs.dev/ferrous-wheel"
)

type transpileResult struct {
	GoCode   string   `json:"goCode"`
	Warnings []string `json:"warnings"`
	Error    string   `json:"error"`
}

func transpile(this js.Value, args []js.Value) interface{} {
	if len(args) < 1 {
		return toJSON(transpileResult{Error: "no source provided"})
	}
	source := []byte(args[0].String())
	goCode, warnings, err := ferrouswheel.TranspileWithOptions(source, ferrouswheel.TranspileOptions{})

	result := transpileResult{GoCode: goCode}
	for _, w := range warnings {
		result.Warnings = append(result.Warnings, fmt.Sprintf("line %d:%d: %s", w.Line, w.Col, w.Message))
	}
	if err != nil {
		result.Error = err.Error()
	}
	return toJSON(result)
}

type verifyJSOpts struct {
	Strict       bool   `json:"strict"`
	OverflowMode string `json:"overflowMode"`
	TCB          bool   `json:"tcb"`
}

func verify(this js.Value, args []js.Value) interface{} {
	if len(args) < 1 {
		return toJSON(map[string]any{"error": "no source provided"})
	}
	source := []byte(args[0].String())
	opts := ferrouswheel.VerifyOptions{}
	showTCB := false
	if len(args) >= 2 && args[1].Type() == js.TypeObject && !args[1].IsNull() {
		var jsOpts verifyJSOpts
		if v := args[1].Get("strict"); v.Type() == js.TypeBoolean {
			jsOpts.Strict = v.Bool()
		}
		if v := args[1].Get("overflowMode"); v.Type() == js.TypeString {
			jsOpts.OverflowMode = v.String()
		}
		if v := args[1].Get("tcb"); v.Type() == js.TypeBoolean {
			jsOpts.TCB = v.Bool()
		}
		opts.Strict = jsOpts.Strict
		opts.OverflowMode = jsOpts.OverflowMode
		showTCB = jsOpts.TCB
	}
	report, err := ferrouswheel.VerifySource(source, opts)
	if err != nil {
		return toJSON(map[string]any{"error": err.Error()})
	}
	resp := map[string]any{
		"report":  report,
		"summary": report.FormatSummary(),
	}
	if showTCB && report.TCB != nil {
		resp["tcb"] = report.TCB
		resp["tcbText"] = report.TCB.FormatText()
	}
	return toJSON(resp)
}

func formatSrc(this js.Value, args []js.Value) interface{} {
	if len(args) < 1 {
		return toJSON(map[string]any{"error": "no source provided"})
	}
	out, err := ferrouswheel.Format([]byte(args[0].String()))
	if err != nil {
		return toJSON(map[string]any{"error": err.Error()})
	}
	return toJSON(map[string]any{"source": string(out)})
}

func lintSrc(this js.Value, args []js.Value) interface{} {
	if len(args) < 1 {
		return toJSON(map[string]any{"error": "no source provided"})
	}
	diags, err := ferrouswheel.Lint([]byte(args[0].String()))
	if err != nil {
		return toJSON(map[string]any{"error": err.Error()})
	}
	return toJSON(map[string]any{"diagnostics": diags})
}

func emitGSX(this js.Value, args []js.Value) interface{} {
	if len(args) < 1 {
		return toJSON(map[string]any{"error": "no source provided"})
	}
	out, err := ferrouswheel.TranspileToGSX([]byte(args[0].String()))
	if err != nil {
		return toJSON(map[string]any{"error": err.Error()})
	}
	return toJSON(map[string]any{"output": out})
}

func emitSelena(this js.Value, args []js.Value) interface{} {
	if len(args) < 1 {
		return toJSON(map[string]any{"error": "no source provided"})
	}
	target := "wgsl"
	if len(args) >= 2 && args[1].Type() == js.TypeString && args[1].String() != "" {
		target = args[1].String()
	}
	out, err := ferrouswheel.ExtractSelenaTarget([]byte(args[0].String()), target)
	if err != nil {
		return toJSON(map[string]any{"error": err.Error()})
	}
	return toJSON(map[string]any{"output": out, "target": target})
}

func emitElio(this js.Value, args []js.Value) interface{} {
	if len(args) < 1 {
		return toJSON(map[string]any{"error": "no source provided"})
	}
	target := "wgsl"
	if len(args) >= 2 && args[1].Type() == js.TypeString && args[1].String() != "" {
		target = args[1].String()
	}
	out, err := ferrouswheel.ExtractElioTarget([]byte(args[0].String()), target)
	if err != nil {
		return toJSON(map[string]any{"error": err.Error()})
	}
	return toJSON(map[string]any{"output": out, "target": target})
}

func toJSON(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func wrapJSCallback(fn func(this js.Value, args []js.Value) interface{}) js.Func {
	return js.FuncOf(func(this js.Value, args []js.Value) (res interface{}) {
		defer func() {
			if rec := recover(); rec != nil {
				res = toJSON(map[string]any{"error": fmt.Sprintf("internal error: %v", rec)})
			}
		}()
		return fn(this, args)
	})
}

func main() {
	js.Global().Set("fwTranspile", wrapJSCallback(transpile))
	js.Global().Set("fwVerify", wrapJSCallback(verify))
	js.Global().Set("fwFormat", wrapJSCallback(formatSrc))
	js.Global().Set("fwLint", wrapJSCallback(lintSrc))
	js.Global().Set("fwEmitGSX", wrapJSCallback(emitGSX))
	js.Global().Set("fwEmitSelena", wrapJSCallback(emitSelena))
	js.Global().Set("fwEmitElio", wrapJSCallback(emitElio))
	select {}
}
