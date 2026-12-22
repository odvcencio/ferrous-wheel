package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	gobuild "go/build"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	ferrouswheel "m31labs.dev/ferrous-wheel"
)

const (
	eusAdapterVersion     = "eusocia.adapter/v1"
	eusAdapterName        = "ferrous-wheel"
	eusAdapterDialect     = "fw"
	eusAdapterDialectVer  = "1"
	eusStatusOK           = "ok"
	eusStatusDomainFailed = "domain_failed"
	eusStatusInfraError   = "infra_error"
	eusMaxNDJSONLineBytes = 16 * 1024 * 1024
	eusMaxStreamBytes     = 4 * 1024 * 1024
	eusTimeoutTailBytes   = 512
)

const usageAdapter = "Usage: ferrous-wheel adapter [serve | schema | lock [--portable] [--command PATH] [--name NAME] [--schema PATH]]\n"

func helpAdapterText() string {
	return usageAdapter + `
Run Ferrous Wheel as an out-of-process Eusocia adapter (eusocia.adapter/v1).

Subcommands:
  serve            Serve NDJSON prepare/invoke/event/result on stdin/stdout (default)
  schema           Print canonical adapter.schema.json for dialect "fw"
  lock             Print a SHA-256-pinned eusocia.adapters.lock JSON for this binary
`
}

// --- Eusocia adapter ABI v1 wire types (zero external dependencies) ---

type eusManifest struct {
	Version        string            `json:"version"`
	Name           string            `json:"name"`
	Dialect        string            `json:"dialect"`
	DialectVersion string            `json:"dialect_version"`
	Description    string            `json:"description,omitempty"`
	Kinds          []eusKindManifest `json:"kinds,omitempty"`
	Capabilities   eusCapabilities   `json:"capabilities"`
}

type eusKindManifest struct {
	Name          string                     `json:"name"`
	Description   string                     `json:"description,omitempty"`
	RequiresLabel bool                       `json:"requires_label"`
	Attributes    map[string]eusAttrManifest `json:"attributes,omitempty"`
	Inputs        []eusPortManifest          `json:"inputs,omitempty"`
	Outputs       []eusPortManifest          `json:"outputs,omitempty"`
	Effects       []string                   `json:"effects,omitempty"`
}

type eusAttrManifest struct {
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Description string `json:"description,omitempty"`
	Deprecated  string `json:"deprecated,omitempty"`
}

type eusPortManifest struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

type eusCapabilities struct {
	StaticMatrix      bool `json:"static_matrix"`
	BoundedScatter    bool `json:"bounded_scatter"`
	TypedArtifacts    bool `json:"typed_artifacts"`
	SecretHandles     bool `json:"secret_handles"`
	Retry             bool `json:"retry"`
	Backoff           bool `json:"backoff"`
	Race              bool `json:"race"`
	BoundedLoop       bool `json:"bounded_loop"`
	Approval          bool `json:"approval"`
	EntityClaims      bool `json:"entity_claims"`
	IsolatedWorkspace bool `json:"isolated_workspace"`
	CostAccounting    bool `json:"cost_accounting"`
	StructuredArgv    bool `json:"structured_argv"`
	RunTelemetry      bool `json:"run_telemetry"`
}

type eusLockfile struct {
	Version  string         `json:"version"`
	Adapters []eusLockEntry `json:"adapters,omitempty"`
}

type eusLockEntry struct {
	Name    string   `json:"name"`
	Dialect string   `json:"dialect"`
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	Schema  string   `json:"schema,omitempty"`
	SHA256  string   `json:"sha256"`
	Sandbox string   `json:"sandbox,omitempty"`
}

type eusMoney struct {
	Micros   int64  `json:"micros"`
	Currency string `json:"currency,omitempty"`
}

type eusValue struct {
	Kind        string              `json:"kind"`
	Bool        bool                `json:"bool,omitempty"`
	Int         int64               `json:"int,omitempty"`
	Decimal     string              `json:"decimal,omitempty"`
	String      string              `json:"string,omitempty"`
	Bytes       int64               `json:"bytes,omitempty"`
	Duration    time.Duration       `json:"duration,omitempty"`
	Money       eusMoney            `json:"money,omitempty"`
	Path        string              `json:"path,omitempty"`
	Command     string              `json:"command,omitempty"`
	List        []eusValue          `json:"list,omitempty"`
	Map         map[string]eusValue `json:"map,omitempty"`
	SecretRef   string              `json:"secret_ref,omitempty"`
	EnvRef      string              `json:"env_ref,omitempty"`
	ArtifactRef string              `json:"artifact_ref,omitempty"`
}

func (v eusValue) MarshalJSON() ([]byte, error) {
	type valueJSON struct {
		Kind        string              `json:"kind"`
		Bool        *bool               `json:"bool,omitempty"`
		Int         *int64              `json:"int,omitempty"`
		Decimal     *string             `json:"decimal,omitempty"`
		String      *string             `json:"string,omitempty"`
		Bytes       *int64              `json:"bytes,omitempty"`
		Duration    *time.Duration      `json:"duration,omitempty"`
		Money       *eusMoney           `json:"money,omitempty"`
		Path        *string             `json:"path,omitempty"`
		Command     *string             `json:"command,omitempty"`
		List        []eusValue          `json:"list,omitempty"`
		Map         map[string]eusValue `json:"map,omitempty"`
		SecretRef   *string             `json:"secret_ref,omitempty"`
		EnvRef      *string             `json:"env_ref,omitempty"`
		ArtifactRef *string             `json:"artifact_ref,omitempty"`
	}
	aux := valueJSON{Kind: v.Kind}
	switch v.Kind {
	case "bool":
		aux.Bool = &v.Bool
	case "int":
		aux.Int = &v.Int
	case "decimal":
		aux.Decimal = &v.Decimal
	case "string":
		aux.String = &v.String
	case "bytes":
		aux.Bytes = &v.Bytes
	case "duration":
		aux.Duration = &v.Duration
	case "money":
		aux.Money = &v.Money
	case "path":
		aux.Path = &v.Path
	case "command":
		aux.Command = &v.Command
	case "list":
		aux.List = v.List
	case "map":
		aux.Map = v.Map
	case "secret_ref":
		aux.SecretRef = &v.SecretRef
	case "env_ref":
		aux.EnvRef = &v.EnvRef
	case "artifact_ref":
		aux.ArtifactRef = &v.ArtifactRef
	case "null", "":
	default:
		if v.Bool {
			aux.Bool = &v.Bool
		}
		if v.Int != 0 {
			aux.Int = &v.Int
		}
		if v.Decimal != "" {
			aux.Decimal = &v.Decimal
		}
		if v.String != "" {
			aux.String = &v.String
		}
		if v.Bytes != 0 {
			aux.Bytes = &v.Bytes
		}
		if v.Duration != 0 {
			aux.Duration = &v.Duration
		}
		if v.Money != (eusMoney{}) {
			aux.Money = &v.Money
		}
		if v.Path != "" {
			aux.Path = &v.Path
		}
		if v.Command != "" {
			aux.Command = &v.Command
		}
		aux.List = v.List
		aux.Map = v.Map
		if v.SecretRef != "" {
			aux.SecretRef = &v.SecretRef
		}
		if v.EnvRef != "" {
			aux.EnvRef = &v.EnvRef
		}
		if v.ArtifactRef != "" {
			aux.ArtifactRef = &v.ArtifactRef
		}
	}
	return json.Marshal(aux)
}

func (v *eusValue) UnmarshalJSON(data []byte) error {
	type valueJSON struct {
		Kind        string              `json:"kind"`
		Bool        *bool               `json:"bool,omitempty"`
		Int         *int64              `json:"int,omitempty"`
		Decimal     *string             `json:"decimal,omitempty"`
		String      *string             `json:"string,omitempty"`
		Bytes       *int64              `json:"bytes,omitempty"`
		Duration    *time.Duration      `json:"duration,omitempty"`
		Money       *eusMoney           `json:"money,omitempty"`
		Path        *string             `json:"path,omitempty"`
		Command     *string             `json:"command,omitempty"`
		List        []eusValue          `json:"list,omitempty"`
		Map         map[string]eusValue `json:"map,omitempty"`
		SecretRef   *string             `json:"secret_ref,omitempty"`
		EnvRef      *string             `json:"env_ref,omitempty"`
		ArtifactRef *string             `json:"artifact_ref,omitempty"`
	}
	var aux valueJSON
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*v = eusValue{Kind: aux.Kind, List: aux.List, Map: aux.Map}
	if aux.Bool != nil {
		v.Bool = *aux.Bool
	}
	if aux.Int != nil {
		v.Int = *aux.Int
	}
	if aux.Decimal != nil {
		v.Decimal = *aux.Decimal
	}
	if aux.String != nil {
		v.String = *aux.String
	}
	if aux.Bytes != nil {
		v.Bytes = *aux.Bytes
	}
	if aux.Duration != nil {
		v.Duration = *aux.Duration
	}
	if aux.Money != nil {
		v.Money = *aux.Money
	}
	if aux.Path != nil {
		v.Path = *aux.Path
	}
	if aux.Command != nil {
		v.Command = *aux.Command
	}
	if aux.SecretRef != nil {
		v.SecretRef = *aux.SecretRef
	}
	if aux.EnvRef != nil {
		v.EnvRef = *aux.EnvRef
	}
	if aux.ArtifactRef != nil {
		v.ArtifactRef = *aux.ArtifactRef
	}
	if v.Kind == "" {
		switch {
		case aux.Bool != nil:
			v.Kind = "bool"
		case aux.Int != nil:
			v.Kind = "int"
		case aux.Decimal != nil:
			v.Kind = "decimal"
		case aux.String != nil:
			v.Kind = "string"
		case aux.Bytes != nil:
			v.Kind = "bytes"
		case aux.Duration != nil:
			v.Kind = "duration"
		case aux.Money != nil:
			v.Kind = "money"
		case aux.Path != nil:
			v.Kind = "path"
		case aux.Command != nil:
			v.Kind = "command"
		case aux.List != nil:
			v.Kind = "list"
		case aux.Map != nil:
			v.Kind = "map"
		case aux.SecretRef != nil:
			v.Kind = "secret_ref"
		case aux.EnvRef != nil:
			v.Kind = "env_ref"
		case aux.ArtifactRef != nil:
			v.Kind = "artifact_ref"
		default:
			v.Kind = "null"
		}
	}
	return nil
}

type eusMessageEnvelope struct {
	Type    string             `json:"type"`
	ID      string             `json:"id,omitempty"`
	Prepare *eusPrepareRequest `json:"prepare,omitempty"`
	Invoke  *eusInvokeRequest  `json:"invoke,omitempty"`
	Event   *eusEvent          `json:"event,omitempty"`
	Result  *eusResult         `json:"result,omitempty"`
	Error   string             `json:"error,omitempty"`
	Payload json.RawMessage    `json:"payload,omitempty"`
}

type eusPrepareRequest struct {
	Version string `json:"version,omitempty"`
}

type eusPrepareResponse struct {
	Ready          bool   `json:"ready"`
	RuntimeVersion string `json:"runtime_version,omitempty"`
	Error          string `json:"error,omitempty"`
}

type eusInvokeRequest struct {
	NodeID           string              `json:"node_id"`
	Kind             string              `json:"kind"`
	Config           map[string]eusValue `json:"config,omitempty"`
	Artifacts        map[string]string   `json:"artifacts,omitempty"`
	Secrets          map[string]string   `json:"secrets,omitempty"`
	WorkspaceDir     string              `json:"workspace_dir,omitempty"`
	CapabilitySocket string              `json:"capability_socket,omitempty"`
	TimeoutMS        int64               `json:"timeout_ms,omitempty"`
}

type eusEvent struct {
	Type          string  `json:"type"`
	Level         string  `json:"level"`
	Message       string  `json:"message"`
	Progress      float64 `json:"progress,omitempty"`
	CostMicrosUSD int64   `json:"cost_micros_usd,omitempty"`
}

type eusResult struct {
	Status          string              `json:"status"`
	Outputs         map[string]eusValue `json:"outputs,omitempty"`
	EvidenceDigests map[string]string   `json:"evidence_digests,omitempty"`
	Error           string              `json:"error,omitempty"`
	CostMicrosUSD   int64               `json:"cost_micros_usd,omitempty"`
}

// --- Value helpers ---

func eusStr(s string) eusValue  { return eusValue{Kind: "string", String: s} }
func eusBool(b bool) eusValue   { return eusValue{Kind: "bool", Bool: b} }
func eusInt(n int64) eusValue   { return eusValue{Kind: "int", Int: n} }
func eusPath(p string) eusValue { return eusValue{Kind: "path", Path: p} }

func eusValueString(v eusValue) (string, bool) {
	switch v.Kind {
	case "string":
		return v.String, true
	case "path":
		return v.Path, true
	case "command":
		return v.Command, true
	case "decimal":
		return v.Decimal, true
	case "env_ref":
		return v.EnvRef, true
	case "artifact_ref":
		return v.ArtifactRef, true
	case "int":
		return strconv.FormatInt(v.Int, 10), true
	case "bool":
		return strconv.FormatBool(v.Bool), true
	case "duration":
		return v.Duration.String(), true
	case "null", "":
		return "", false
	default:
		if v.String != "" {
			return v.String, true
		}
		if v.Path != "" {
			return v.Path, true
		}
		return "", false
	}
}

func eusConfigString(cfg map[string]eusValue, key string) (string, bool) {
	v, ok := cfg[key]
	if !ok {
		return "", false
	}
	return eusValueString(v)
}

func eusConfigBool(cfg map[string]eusValue, key string) (bool, bool, error) {
	v, ok := cfg[key]
	if !ok || v.Kind == "null" || v.Kind == "" {
		return false, false, nil
	}
	if v.Kind != "bool" {
		return false, true, fmt.Errorf("config %q must be a bool (got %q)", key, v.Kind)
	}
	return v.Bool, true, nil
}

func eusConfigStringList(cfg map[string]eusValue, key string) ([]string, error) {
	v, ok := cfg[key]
	if !ok || v.Kind == "null" || v.Kind == "" {
		return nil, nil
	}
	if v.Kind == "string" {
		return []string{v.String}, nil
	}
	if v.Kind != "list" {
		return nil, fmt.Errorf("config %q must be a list<string> (got %q)", key, v.Kind)
	}
	out := make([]string, 0, len(v.List))
	for i, item := range v.List {
		s, ok := eusValueString(item)
		if !ok {
			return nil, fmt.Errorf("config %q[%d] cannot be converted to string (kind %q)", key, i, item.Kind)
		}
		out = append(out, s)
	}
	return out, nil
}

func eusConfigStringMap(cfg map[string]eusValue, key string) (map[string]string, error) {
	v, ok := cfg[key]
	if !ok || v.Kind == "null" || v.Kind == "" {
		return nil, nil
	}
	if v.Kind != "map" {
		return nil, fmt.Errorf("config %q must be a map<string,string> (got %q)", key, v.Kind)
	}
	out := make(map[string]string, len(v.Map))
	for k, item := range v.Map {
		s, ok := eusValueString(item)
		if !ok {
			return nil, fmt.Errorf("config %q[%q] cannot be converted to string (kind %q)", key, k, item.Kind)
		}
		out[k] = s
	}
	return out, nil
}

func goValueToEusValue(v any) eusValue {
	switch x := v.(type) {
	case nil:
		return eusValue{Kind: "null"}
	case bool:
		return eusBool(x)
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return eusInt(i)
		}
		return eusValue{Kind: "decimal", Decimal: x.String()}
	case string:
		return eusStr(x)
	case float64:
		if x == float64(int64(x)) {
			return eusInt(int64(x))
		}
		return eusValue{Kind: "decimal", Decimal: strconv.FormatFloat(x, 'g', -1, 64)}
	case []any:
		list := make([]eusValue, len(x))
		for i, elem := range x {
			list[i] = goValueToEusValue(elem)
		}
		return eusValue{Kind: "list", List: list}
	case map[string]any:
		m := make(map[string]eusValue, len(x))
		for k, elem := range x {
			m[k] = goValueToEusValue(elem)
		}
		return eusValue{Kind: "map", Map: m}
	default:
		return eusStr(fmt.Sprint(x))
	}
}

func eusValueToGo(v eusValue) any {
	switch v.Kind {
	case "null", "":
		return nil
	case "bool":
		return v.Bool
	case "int":
		return v.Int
	case "decimal":
		if n, err := strconv.ParseFloat(v.Decimal, 64); err == nil {
			return n
		}
		return v.Decimal
	case "string":
		return v.String
	case "bytes":
		return v.Bytes
	case "duration":
		return v.Duration.String()
	case "money":
		return map[string]any{"micros": v.Money.Micros, "currency": v.Money.Currency}
	case "path":
		return v.Path
	case "command":
		return v.Command
	case "list":
		out := make([]any, len(v.List))
		for i, elem := range v.List {
			out[i] = eusValueToGo(elem)
		}
		return out
	case "map":
		out := make(map[string]any, len(v.Map))
		for k, elem := range v.Map {
			out[k] = eusValueToGo(elem)
		}
		return out
	case "secret_ref":
		return v.SecretRef
	case "env_ref":
		return v.EnvRef
	case "artifact_ref":
		return v.ArtifactRef
	default:
		if v.String != "" {
			return v.String
		}
		if v.Path != "" {
			return v.Path
		}
		return nil
	}
}

func eusConfigVarsMap(cfg map[string]eusValue, key string) (map[string]any, map[string]string, error) {
	v, ok := cfg[key]
	if !ok || v.Kind == "null" || v.Kind == "" {
		return nil, nil, nil
	}
	if v.Kind != "map" {
		return nil, nil, fmt.Errorf("config %q must be a map (got %q)", key, v.Kind)
	}
	goMap := make(map[string]any, len(v.Map))
	scalars := make(map[string]string)
	for k, item := range v.Map {
		goMap[k] = eusValueToGo(item)
		switch item.Kind {
		case "string", "path", "command", "decimal", "int", "bool", "duration":
			if s, ok := eusValueString(item); ok {
				scalars[k] = s
			}
		}
	}
	return goMap, scalars, nil
}

func decodeJSONToEusValue(raw string) (eusValue, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return eusValue{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return eusValue{}, errors.New("trailing data after JSON value")
	}
	return goValueToEusValue(parsed), nil
}

// --- Manifest & lockfile ---

func ferrousWheelAdapterManifest() eusManifest {
	return eusManifest{
		Version:        eusAdapterVersion,
		Name:           eusAdapterName,
		Dialect:        eusAdapterDialect,
		DialectVersion: eusAdapterDialectVer,
		Description:    "Ferrous Wheel out-of-process adapter for running, evaluating, verifying, testing, and transpiling .fw code as Eusocia pipeline steps.",
		Kinds: []eusKindManifest{
			{
				Name:          "eval",
				Description:   "Compile (with binary caching) and execute an inline Ferrous Wheel snippet.",
				RequiresLabel: true,
				Attributes: map[string]eusAttrManifest{
					"code":       {Type: "string", Required: true, Description: "Inline .fw source code to execute."},
					"args":       {Type: "list<string>", Required: false, Description: "Arguments forwarded to the script."},
					"stdin":      {Type: "string", Required: false, Description: "Optional stdin payload for the script."},
					"input":      {Type: "string", Required: false, Description: "Optional input payload exposed as FW_EUS_INPUT / ops.StepInput()."},
					"vars":       {Type: "map", Required: false, Description: "Structured input variables exposed via FW_EUS_VARS JSON and FW_VAR_<KEY> (ops.StepVars())."},
					"policy":     {Type: "path", Required: false, Description: "Optional static security policy JSON path."},
					"parse_json": {Type: "bool", Required: false, Description: "Require trimmed stdout to decode as JSON into the json output port."},
				},
				Inputs: []eusPortManifest{
					{Name: "input", Type: "string", Required: false},
				},
				Outputs: []eusPortManifest{
					{Name: "stdout", Type: "string", Required: true},
					{Name: "stderr", Type: "string", Required: true},
					{Name: "result", Type: "string", Required: true},
					{Name: "exit_code", Type: "int", Required: true},
					{Name: "ok", Type: "bool", Required: true},
					{Name: "json", Type: "map", Required: false},
				},
				Effects: []string{"process:exec", "fs:read", "fs:write"},
			},
			{
				Name:          "run",
				Description:   "Compile (with binary caching) and execute a .fw script file or package directory.",
				RequiresLabel: true,
				Attributes: map[string]eusAttrManifest{
					"file":       {Type: "path", Required: true, Description: "Path to a .fw file or package directory (relative to workspace_dir if not absolute)."},
					"args":       {Type: "list<string>", Required: false, Description: "Arguments forwarded to the script."},
					"stdin":      {Type: "string", Required: false, Description: "Optional stdin payload for the script."},
					"input":      {Type: "string", Required: false, Description: "Optional input payload exposed as FW_EUS_INPUT / ops.StepInput()."},
					"vars":       {Type: "map", Required: false, Description: "Structured input variables exposed via FW_EUS_VARS JSON and FW_VAR_<KEY> (ops.StepVars())."},
					"policy":     {Type: "path", Required: false, Description: "Optional static security policy JSON path."},
					"parse_json": {Type: "bool", Required: false, Description: "Require trimmed stdout to decode as JSON into the json output port."},
				},
				Inputs: []eusPortManifest{
					{Name: "input", Type: "string", Required: false},
				},
				Outputs: []eusPortManifest{
					{Name: "stdout", Type: "string", Required: true},
					{Name: "stderr", Type: "string", Required: true},
					{Name: "result", Type: "string", Required: true},
					{Name: "exit_code", Type: "int", Required: true},
					{Name: "ok", Type: "bool", Required: true},
					{Name: "json", Type: "map", Required: false},
				},
				Effects: []string{"process:exec", "fs:read", "fs:write"},
			},
			{
				Name:          "verify",
				Description:   "Statically verify Ferrous Wheel theorems, contracts, invariants, and lock ordering.",
				RequiresLabel: true,
				Attributes: map[string]eusAttrManifest{
					"path":     {Type: "path", Required: false, Description: "Path to a .fw file or directory to verify."},
					"code":     {Type: "string", Required: false, Description: "Inline .fw source to verify (when path is omitted)."},
					"strict":   {Type: "bool", Required: false, Description: "Fail when any proof obligation is unproved, bounded, runtime-checked, or skipped."},
					"prover":   {Type: "string", Required: false, Description: "Prover mode: builtin (default), auto, z3, cvc5, or lean."},
					"overflow": {Type: "string", Required: false, Description: "Overflow model: unbounded-Z (default), bv64, or checked."},
					"tcb":      {Type: "bool", Required: false, Description: "Include the explicit TCB / assumptions report in JSON output."},
					"explain":  {Type: "bool", Required: false, Description: "Include detailed proof explanation traces in summary."},
				},
				Outputs: []eusPortManifest{
					{Name: "report", Type: "string", Required: true},
					{Name: "summary", Type: "string", Required: true},
					{Name: "proved", Type: "int", Required: true},
					{Name: "failed", Type: "int", Required: true},
					{Name: "unproved", Type: "int", Required: true},
					{Name: "ok", Type: "bool", Required: true},
					{Name: "evidence", Type: "evidence<string>", Required: false},
				},
				Effects: []string{"fs:read"},
			},
			{
				Name:          "test",
				Description:   "Run .fw and *_test.fw unit tests via an out-of-tree Go overlay.",
				RequiresLabel: true,
				Attributes: map[string]eusAttrManifest{
					"path":       {Type: "path", Required: false, Description: "Target directory or *_test.fw file (defaults to workspace_dir)."},
					"run_filter": {Type: "string", Required: false, Description: "Regex passed to go test -run."},
					"race":       {Type: "bool", Required: false, Description: "Enable go test -race."},
					"verbose":    {Type: "bool", Required: false, Description: "Enable go test -v."},
					"flags":      {Type: "list<string>", Required: false, Description: "Additional go test flags."},
					"args":       {Type: "list<string>", Required: false, Description: "Arguments forwarded to the compiled test binary."},
				},
				Outputs: []eusPortManifest{
					{Name: "stdout", Type: "string", Required: true},
					{Name: "stderr", Type: "string", Required: true},
					{Name: "result", Type: "string", Required: true},
					{Name: "exit_code", Type: "int", Required: true},
					{Name: "ok", Type: "bool", Required: true},
					{Name: "passed", Type: "int", Required: true},
					{Name: "failed", Type: "int", Required: true},
					{Name: "skipped", Type: "int", Required: true},
					{Name: "failed_tests", Type: "list<string>", Required: false},
				},
				Effects: []string{"process:exec", "fs:read"},
			},
			{
				Name:          "emit",
				Description:   "Transpile Ferrous Wheel source to Go, GoSX, Selena, or Elio.",
				RequiresLabel: true,
				Attributes: map[string]eusAttrManifest{
					"path":   {Type: "path", Required: false, Description: "Path to a .fw source file to transpile."},
					"code":   {Type: "string", Required: false, Description: "Inline .fw source to transpile (when path is omitted)."},
					"target": {Type: "string", Required: false, Description: "Output target format: go (default), gsx, selena[:backend], or elio[:backend]."},
					"format": {Type: "string", Required: false, Description: "Alias for target."},
					"out":    {Type: "path", Required: false, Description: "Optional file path to write the emitted source."},
				},
				Outputs: []eusPortManifest{
					{Name: "code", Type: "string", Required: true},
					{Name: "result", Type: "string", Required: true},
					{Name: "out", Type: "path", Required: false},
					{Name: "ok", Type: "bool", Required: true},
				},
				Effects: []string{"fs:read", "fs:write"},
			},
		},
		Capabilities: eusCapabilities{
			TypedArtifacts: true,
			SecretHandles:  true,
			StructuredArgv: true,
		},
	}
}

func sha256FileHex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func sha256Digest(parts ...string) string {
	h := sha256.New()
	for i, p := range parts {
		if i > 0 {
			h.Write([]byte{0})
		}
		h.Write([]byte(p))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func writeIndentedJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// --- CLI entrypoint ---

func runAdapterCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	sub := "serve"
	subArgs := args
	if len(args) > 0 {
		if isHelpFlag(args[0]) {
			fmt.Fprint(stdout, helpAdapterText())
			return 0
		}
		sub = args[0]
		subArgs = args[1:]
	}
	switch sub {
	case "serve":
		for _, a := range subArgs {
			if isHelpFlag(a) {
				fmt.Fprint(stdout, helpAdapterText())
				return 0
			}
		}
		if len(subArgs) > 0 {
			fmt.Fprint(stderr, usageAdapter)
			return 1
		}
		if err := serveEusociaAdapter(stdin, stdout); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	case "schema":
		for _, a := range subArgs {
			if isHelpFlag(a) {
				fmt.Fprint(stdout, helpAdapterText())
				return 0
			}
		}
		if len(subArgs) > 0 {
			fmt.Fprint(stderr, usageAdapter)
			return 1
		}
		if err := writeIndentedJSON(stdout, ferrousWheelAdapterManifest()); err != nil {
			fmt.Fprintf(stderr, "error: encode schema: %v\n", err)
			return 1
		}
		return 0
	case "lock":
		command := ""
		name := eusAdapterName
		schema := ""
		portable := false
		for i := 0; i < len(subArgs); i++ {
			a := subArgs[i]
			switch {
			case isHelpFlag(a):
				fmt.Fprint(stdout, helpAdapterText())
				return 0
			case a == "--portable":
				portable = true
			case a == "--command":
				if i+1 >= len(subArgs) || subArgs[i+1] == "" {
					fmt.Fprint(stderr, usageAdapter)
					return 1
				}
				i++
				command = subArgs[i]
			case strings.HasPrefix(a, "--command="):
				command = strings.TrimPrefix(a, "--command=")
			case a == "--name":
				if i+1 >= len(subArgs) || subArgs[i+1] == "" {
					fmt.Fprint(stderr, usageAdapter)
					return 1
				}
				i++
				name = subArgs[i]
			case strings.HasPrefix(a, "--name="):
				name = strings.TrimPrefix(a, "--name=")
			case a == "--schema":
				if i+1 >= len(subArgs) || subArgs[i+1] == "" {
					fmt.Fprint(stderr, usageAdapter)
					return 1
				}
				i++
				schema = subArgs[i]
			case strings.HasPrefix(a, "--schema="):
				schema = strings.TrimPrefix(a, "--schema=")
			default:
				fmt.Fprint(stderr, usageAdapter)
				return 1
			}
		}
		var hashTarget string
		switch {
		case portable:
			if command != "" {
				fmt.Fprint(stderr, usageAdapter)
				return 1
			}
			exe, err := os.Executable()
			if err != nil {
				fmt.Fprintf(stderr, "error: resolve executable: %v\n", err)
				return 1
			}
			if realExe, err := filepath.EvalSymlinks(exe); err == nil {
				exe = realExe
			}
			command = eusAdapterName
			hashTarget = exe
		case command == "":
			exe, err := os.Executable()
			if err != nil {
				fmt.Fprintf(stderr, "error: resolve executable: %v\n", err)
				return 1
			}
			if realExe, err := filepath.EvalSymlinks(exe); err == nil {
				exe = realExe
			}
			command = exe
			hashTarget = exe
		case !strings.ContainsRune(command, filepath.Separator) && !strings.ContainsRune(command, '/'):
			resolved, err := exec.LookPath(command)
			if err != nil {
				fmt.Fprintf(stderr, "error: resolve command %s on PATH: %v\n", command, err)
				return 1
			}
			hashTarget = resolved
		default:
			hashTarget = command
		}
		digest, err := sha256FileHex(hashTarget)
		if err != nil {
			fmt.Fprintf(stderr, "error: hash %s: %v\n", hashTarget, err)
			return 1
		}
		lf := eusLockfile{
			Version: eusAdapterVersion,
			Adapters: []eusLockEntry{
				{
					Name:    name,
					Dialect: eusAdapterDialect,
					Command: command,
					Args:    []string{"adapter"},
					Schema:  schema,
					SHA256:  digest,
				},
			},
		}
		if err := writeIndentedJSON(stdout, lf); err != nil {
			fmt.Fprintf(stderr, "error: encode lockfile: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "Unknown adapter subcommand: %s\n%s", sub, usageAdapter)
		return 1
	}
}

// --- NDJSON server loop ---

type eusSender struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func newEusSender(w io.Writer) *eusSender {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return &eusSender{enc: enc}
}

func (s *eusSender) send(env eusMessageEnvelope) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enc.Encode(env)
}

func (s *eusSender) emitEvent(id, typ, level, msg string, progress float64) {
	_ = s.send(eusMessageEnvelope{
		Type: "event",
		ID:   id,
		Event: &eusEvent{
			Type:     typ,
			Level:    level,
			Message:  msg,
			Progress: progress,
		},
	})
}

func (s *eusSender) sendResult(id string, res eusResult) error {
	return s.send(eusMessageEnvelope{
		Type:   "result",
		ID:     id,
		Result: &res,
	})
}

func readAdapterNDJSONLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(frag) > 0 {
			if len(line)+len(frag) > eusMaxNDJSONLineBytes {
				return nil, fmt.Errorf("NDJSON line exceeds %d bytes", eusMaxNDJSONLineBytes)
			}
			line = append(line, frag...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(line) > 0 {
					return line, nil
				}
				return nil, io.EOF
			}
			if len(line) > 0 {
				return line, err
			}
			return nil, err
		}
		return line, nil
	}
}

func serveEusociaAdapter(stdin io.Reader, stdout io.Writer) error {
	reader := bufio.NewReader(stdin)
	sender := newEusSender(stdout)
	for {
		line, err := readAdapterNDJSONLine(reader)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			_ = sender.sendResult("", eusResult{
				Status: eusStatusInfraError,
				Error:  fmt.Sprintf("read NDJSON message: %v", err),
			})
			return nil
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var env eusMessageEnvelope
		if err := json.Unmarshal(trimmed, &env); err != nil {
			_ = sender.sendResult("", eusResult{
				Status: eusStatusInfraError,
				Error:  fmt.Sprintf("malformed NDJSON message: %v", err),
			})
			continue
		}
		switch env.Type {
		case "prepare":
			handleEusPrepare(sender, env)
		case "invoke":
			handleEusInvoke(sender, env)
		default:
			_ = sender.sendResult(env.ID, eusResult{
				Status: eusStatusInfraError,
				Error:  fmt.Sprintf("unsupported message type %q", env.Type),
			})
		}
	}
}

func handleEusPrepare(sender *eusSender, env eusMessageEnvelope) {
	want := ""
	if env.Prepare != nil {
		want = strings.TrimSpace(env.Prepare.Version)
	}
	var resp eusPrepareResponse
	if want != "" && want != eusAdapterVersion {
		resp = eusPrepareResponse{
			Ready: false,
			Error: fmt.Sprintf("unsupported adapter version %q, want %q", want, eusAdapterVersion),
		}
	} else {
		resp = eusPrepareResponse{
			Ready:          true,
			RuntimeVersion: versionLine(),
		}
	}
	raw, _ := json.Marshal(resp)
	_ = sender.send(eusMessageEnvelope{
		Type:    "prepare",
		ID:      env.ID,
		Payload: raw,
	})
}

func handleEusInvoke(sender *eusSender, env eusMessageEnvelope) {
	defer func() {
		if r := recover(); r != nil {
			_ = sender.sendResult(env.ID, eusResult{
				Status: eusStatusInfraError,
				Error:  fmt.Sprintf("internal adapter panic: %v", r),
			})
		}
	}()
	if env.Invoke == nil {
		_ = sender.sendResult(env.ID, eusResult{
			Status: eusStatusInfraError,
			Error:  "invoke message missing invoke payload",
		})
		return
	}
	req := *env.Invoke
	ctx := context.Background()
	cancel := func() {}
	if req.TimeoutMS > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutMS)*time.Millisecond)
	}
	defer cancel()

	var res eusResult
	switch req.Kind {
	case "eval":
		res = invokeEusEval(ctx, sender, env.ID, req)
	case "run":
		res = invokeEusRun(ctx, sender, env.ID, req)
	case "verify":
		res = invokeEusVerify(ctx, sender, env.ID, req)
	case "test":
		res = invokeEusTest(ctx, sender, env.ID, req)
	case "emit":
		res = invokeEusEmit(ctx, sender, env.ID, req)
	default:
		res = eusResult{
			Status: eusStatusInfraError,
			Error:  fmt.Sprintf("unsupported fw kind %q", req.Kind),
		}
	}
	_ = sender.sendResult(env.ID, res)
}

// --- Shared invocation helpers ---

func resolveEusWorkspace(req eusInvokeRequest) string {
	if ws := strings.TrimSpace(req.WorkspaceDir); ws != "" {
		return ws
	}
	return "."
}

func resolveEusPath(workspace, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(workspace, p)
}

func redactSecrets(text string, secrets map[string]string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	vals := make([]string, 0, len(secrets))
	for _, v := range secrets {
		if v != "" {
			vals = append(vals, v)
		}
	}
	if len(vals) == 0 {
		return text
	}
	sort.Slice(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
	for _, v := range vals {
		text = strings.ReplaceAll(text, v, "[REDACTED]")
	}
	return text
}

func emitWarningsAsEvents(sender *eusSender, id string, warnings []ferrouswheel.Warning) {
	for _, w := range warnings {
		msg := w.Message
		if w.Line > 0 {
			msg = fmt.Sprintf("line %d:%d: %s", w.Line, w.Col, w.Message)
		}
		sender.emitEvent(id, "warning", "warn", msg, 0)
	}
}

func tailSnippet(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) <= maxBytes {
		return s
	}
	return "..." + s[len(s)-maxBytes:]
}

type eusLogWriter struct {
	mu        sync.Mutex
	sender    *eusSender
	id        string
	level     string
	secrets   map[string]string
	buf       bytes.Buffer
	lineBuf   []byte
	maxBytes  int
	truncated bool
}

func newEusLogWriter(sender *eusSender, id, level string, secrets map[string]string) *eusLogWriter {
	return &eusLogWriter{
		sender:   sender,
		id:       id,
		level:    level,
		secrets:  secrets,
		maxBytes: eusMaxStreamBytes,
	}
}

func (w *eusLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf.Len() < w.maxBytes {
		rem := w.maxBytes - w.buf.Len()
		if len(p) <= rem {
			w.buf.Write(p)
		} else {
			w.buf.Write(p[:rem])
			w.truncated = true
		}
	} else if len(p) > 0 {
		w.truncated = true
	}
	w.lineBuf = append(w.lineBuf, p...)
	for {
		idx := bytes.IndexByte(w.lineBuf, '\n')
		if idx < 0 {
			if len(w.lineBuf) > 16*1024 {
				msg := redactSecrets(string(w.lineBuf[:16*1024]), w.secrets)
				w.lineBuf = w.lineBuf[16*1024:]
				if w.sender != nil {
					w.sender.emitEvent(w.id, "log", w.level, msg, 0)
				}
			}
			break
		}
		line := strings.TrimRight(string(w.lineBuf[:idx]), "\r")
		w.lineBuf = w.lineBuf[idx+1:]
		if w.sender != nil && line != "" {
			w.sender.emitEvent(w.id, "log", w.level, redactSecrets(line, w.secrets), 0)
		}
	}
	return len(p), nil
}

func (w *eusLogWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.lineBuf) > 0 {
		line := strings.TrimRight(string(w.lineBuf), "\r\n")
		w.lineBuf = nil
		if w.sender != nil && line != "" {
			w.sender.emitEvent(w.id, "log", w.level, redactSecrets(line, w.secrets), 0)
		}
	}
}

func (w *eusLogWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.buf.String()
	if w.truncated {
		out += "\n...[truncated]..."
	}
	return out
}

type goTestEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

type goTestJSONWriter struct {
	mu          sync.Mutex
	sender      *eusSender
	id          string
	secrets     map[string]string
	outBuf      bytes.Buffer
	lineBuf     []byte
	maxBytes    int
	truncated   bool
	passed      int64
	failed      int64
	skipped     int64
	failedSet   map[string]bool
	failedTests []string
	pkgFailed   []string
	rawFallback bool
}

func newGoTestJSONWriter(sender *eusSender, id string, secrets map[string]string) *goTestJSONWriter {
	return &goTestJSONWriter{
		sender:    sender,
		id:        id,
		secrets:   secrets,
		maxBytes:  eusMaxStreamBytes,
		failedSet: make(map[string]bool),
	}
}

func (w *goTestJSONWriter) appendOutput(s string) {
	if w.outBuf.Len() < w.maxBytes {
		rem := w.maxBytes - w.outBuf.Len()
		if len(s) <= rem {
			w.outBuf.WriteString(s)
		} else {
			w.outBuf.WriteString(s[:rem])
			w.truncated = true
		}
	} else if len(s) > 0 {
		w.truncated = true
	}
}

func (w *goTestJSONWriter) handleLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	var ev goTestEvent
	if trimmed[0] != '{' || json.Unmarshal(trimmed, &ev) != nil || ev.Action == "" {
		w.rawFallback = true
		text := string(line)
		w.appendOutput(text + "\n")
		if w.sender != nil {
			w.sender.emitEvent(w.id, "log", "info", redactSecrets(strings.TrimRight(text, "\r"), w.secrets), 0)
		}
		return
	}
	if ev.Output != "" {
		w.appendOutput(ev.Output)
	}
	switch ev.Action {
	case "pass":
		if ev.Test != "" {
			w.passed++
			if w.sender != nil {
				w.sender.emitEvent(w.id, "test", "info", "PASS "+ev.Test, 0)
			}
		}
	case "fail":
		if ev.Test != "" {
			w.failed++
			if !w.failedSet[ev.Test] {
				w.failedSet[ev.Test] = true
				w.failedTests = append(w.failedTests, ev.Test)
			}
			if w.sender != nil {
				w.sender.emitEvent(w.id, "test", "warn", "FAIL "+ev.Test, 0)
			}
		} else if ev.Package != "" {
			w.pkgFailed = append(w.pkgFailed, ev.Package)
		}
	case "skip":
		if ev.Test != "" {
			w.skipped++
		}
	}
}

func (w *goTestJSONWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lineBuf = append(w.lineBuf, p...)
	for {
		idx := bytes.IndexByte(w.lineBuf, '\n')
		if idx < 0 {
			break
		}
		line := append([]byte(nil), w.lineBuf[:idx]...)
		w.lineBuf = w.lineBuf[idx+1:]
		w.handleLine(line)
	}
	return len(p), nil
}

func (w *goTestJSONWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.lineBuf) > 0 {
		line := append([]byte(nil), w.lineBuf...)
		w.lineBuf = nil
		w.handleLine(line)
	}
}

func (w *goTestJSONWriter) snapshot() (stdout string, passed, failed, skipped int64, failedTests []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.outBuf.String()
	if w.truncated {
		out += "\n...[truncated]..."
	}
	ft := append([]string(nil), w.failedTests...)
	if len(ft) == 0 && len(w.pkgFailed) > 0 {
		ft = append(ft, w.pkgFailed...)
	}
	sort.Strings(ft)
	return out, w.passed, w.failed, w.skipped, ft
}

func sourceDigestForStaged(staged *stagedFWPackage, fallback string) string {
	h := sha256.New()
	if staged != nil {
		if staged.fwSourcePackage != nil && len(staged.fwSourcePackage.files) > 0 {
			files := make([]fwPackageFile, len(staged.fwSourcePackage.files))
			copy(files, staged.fwSourcePackage.files)
			sort.Slice(files, func(i, j int) bool { return files[i].relative < files[j].relative })
			for _, f := range files {
				h.Write([]byte(f.relative))
				h.Write([]byte{0})
				h.Write(f.source)
				h.Write([]byte{0})
			}
			return hex.EncodeToString(h.Sum(nil))
		}
		if len(staged.source) > 0 {
			h.Write(staged.source)
			return hex.EncodeToString(h.Sum(nil))
		}
	}
	h.Write([]byte(fallback))
	return hex.EncodeToString(h.Sum(nil))
}

func dirFWSourceDigest(target string) string {
	h := sha256.New()
	info, err := os.Stat(target)
	if err != nil {
		h.Write([]byte(target))
		return hex.EncodeToString(h.Sum(nil))
	}
	if !info.IsDir() {
		if data, rerr := os.ReadFile(target); rerr == nil {
			h.Write(data)
			return hex.EncodeToString(h.Sum(nil))
		}
		h.Write([]byte(target))
		return hex.EncodeToString(h.Sum(nil))
	}
	targets, terr := collectVerifyTargets([]string{target})
	if terr != nil || len(targets) == 0 {
		h.Write([]byte(target))
		return hex.EncodeToString(h.Sum(nil))
	}
	var allFiles []string
	for _, t := range targets {
		allFiles = append(allFiles, t.files...)
	}
	sort.Strings(allFiles)
	for _, f := range allFiles {
		rel, rerr := filepath.Rel(target, f)
		if rerr != nil {
			rel = f
		}
		h.Write([]byte(rel))
		h.Write([]byte{0})
		if data, err := os.ReadFile(f); err == nil {
			h.Write(data)
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func buildEusEnv(req eusInvokeRequest, extra map[string]string, varsJSON string, scalarVars map[string]string, inputOverride string, hasInputOverride bool) []string {
	merged := make(map[string]string)
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok {
			merged[k] = v
		}
	}
	merged["FW_EUS_NODE_ID"] = req.NodeID
	merged["FW_EUS_KIND"] = req.Kind
	merged["FW_EUS_WORKSPACE"] = resolveEusWorkspace(req)
	for name, val := range req.Artifacts {
		envKey := "FW_EUS_ARTIFACT_" + sanitizeEnvSegment(name)
		merged[envKey] = val
		if name == "input" {
			merged["FW_EUS_INPUT"] = val
		}
	}
	if hasInputOverride {
		merged["FW_EUS_INPUT"] = inputOverride
	}
	if varsJSON != "" {
		merged["FW_EUS_VARS"] = varsJSON
	}
	for k, v := range scalarVars {
		merged["FW_VAR_"+sanitizeEnvSegment(k)] = v
	}
	for k, v := range extra {
		merged[k] = v
	}
	for k, v := range req.Secrets {
		merged[k] = v
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

func prepareEusStepEnv(req eusInvokeRequest) ([]string, error) {
	extraEnv, err := eusConfigStringMap(req.Config, "env")
	if err != nil {
		return nil, err
	}
	varsMap, scalarVars, err := eusConfigVarsMap(req.Config, "vars")
	if err != nil {
		return nil, err
	}
	varsJSON := ""
	if len(varsMap) > 0 {
		raw, merr := json.Marshal(varsMap)
		if merr != nil {
			return nil, fmt.Errorf("encode config 'vars': %w", merr)
		}
		varsJSON = string(raw)
	}
	inputOverride, hasInputOverride := eusConfigString(req.Config, "input")
	return buildEusEnv(req, extraEnv, varsJSON, scalarVars, inputOverride, hasInputOverride), nil
}

func sanitizeEnvSegment(name string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(name) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "VALUE"
	}
	return b.String()
}

func resolveEusStdin(req eusInvokeRequest) io.Reader {
	if s, ok := eusConfigString(req.Config, "stdin"); ok {
		return strings.NewReader(s)
	}
	if s, ok := req.Artifacts["stdin"]; ok {
		return strings.NewReader(s)
	}
	return bytes.NewReader(nil)
}

func loadEusPolicy(workspace string, cfg map[string]eusValue) (*loadedPolicy, error) {
	policyPath, ok := eusConfigString(cfg, "policy")
	if !ok || strings.TrimSpace(policyPath) == "" {
		return nil, nil
	}
	return loadCLIPolicy(resolveEusPath(workspace, policyPath))
}

func finalizeExecResult(kind, inputDigest, stdoutText, stderrText string, parseJSON bool, runErr error, ctx context.Context, secrets map[string]string) eusResult {
	if runErr != nil && (errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runErr, context.Canceled) || ctx.Err() != nil) {
		msg := runErr.Error()
		if cerr := ctx.Err(); cerr != nil {
			msg = cerr.Error()
		}
		tail := tailSnippet(redactSecrets(stderrText, secrets), eusTimeoutTailBytes)
		if tail == "" {
			tail = tailSnippet(redactSecrets(stdoutText, secrets), eusTimeoutTailBytes)
		}
		errMsg := fmt.Sprintf("fw.%s canceled: %s", kind, msg)
		if tail != "" {
			errMsg += " (last output: " + tail + ")"
		}
		return eusResult{
			Status: eusStatusInfraError,
			Outputs: map[string]eusValue{
				"stdout": eusStr(stdoutText),
				"stderr": eusStr(stderrText),
				"ok":     eusBool(false),
			},
			Error: errMsg,
		}
	}

	exitCode := int64(0)
	status := eusStatusOK
	errMsg := ""
	if runErr != nil {
		status = eusStatusDomainFailed
		var exitErr *exitStatusError
		if errors.As(runErr, &exitErr) {
			exitCode = int64(exitErr.code)
			errMsg = exitErr.Error()
		} else {
			exitCode = 1
			errMsg = runErr.Error()
		}
	}

	trimmed := strings.TrimRight(stdoutText, "\r\n")
	outputs := map[string]eusValue{
		"stdout":    eusStr(stdoutText),
		"stderr":    eusStr(stderrText),
		"result":    eusStr(trimmed),
		"exit_code": eusInt(exitCode),
		"ok":        eusBool(status == eusStatusOK),
	}

	if parseJSON {
		if status == eusStatusOK {
			parsed, jerr := decodeJSONToEusValue(strings.TrimSpace(stdoutText))
			if jerr != nil {
				status = eusStatusDomainFailed
				errMsg = fmt.Sprintf("fw.%s parse_json: %v", kind, jerr)
				outputs["ok"] = eusBool(false)
			} else {
				outputs["json"] = parsed
			}
		}
	} else {
		candidate := strings.TrimSpace(stdoutText)
		if strings.HasPrefix(candidate, "{") || strings.HasPrefix(candidate, "[") {
			if parsed, jerr := decodeJSONToEusValue(candidate); jerr == nil {
				outputs["json"] = parsed
			}
		}
	}

	return eusResult{
		Status:  status,
		Outputs: outputs,
		EvidenceDigests: map[string]string{
			kind: sha256Digest(kind, inputDigest, stdoutText, strconv.FormatInt(exitCode, 10)),
		},
		Error: errMsg,
	}
}

// --- Kind handlers ---

func invokeEusEval(ctx context.Context, sender *eusSender, id string, req eusInvokeRequest) eusResult {
	code, ok := eusConfigString(req.Config, "code")
	if !ok || strings.TrimSpace(code) == "" {
		return eusResult{
			Status: eusStatusDomainFailed,
			Error:  "missing required config 'code' (string)",
		}
	}
	scriptArgs, err := eusConfigStringList(req.Config, "args")
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}
	stepEnv, err := prepareEusStepEnv(req)
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}
	parseJSON, _, err := eusConfigBool(req.Config, "parse_json")
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}

	ws := resolveEusWorkspace(req)
	check, err := loadEusPolicy(ws, req.Config)
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}

	sender.emitEvent(id, "progress", "info", "staging inline ferrous-wheel snippet", 0.1)
	staged, err := stageInlineSourceWithOptions("<eus:eval>", "", []byte(code), check, nil)
	if err != nil {
		return eusResult{
			Status: eusStatusDomainFailed,
			Error:  err.Error(),
		}
	}
	defer func() { staged.cleanup() }()
	emitWarningsAsEvents(sender, id, staged.warnings)

	sender.emitEvent(id, "progress", "info", "executing ferrous-wheel snippet", 0.5)
	outLog := newEusLogWriter(sender, id, "info", req.Secrets)
	errLog := newEusLogWriter(sender, id, "warn", req.Secrets)
	runErr := executeStagedWithOptions(staged, stagedExecOptions{
		ctx:           ctx,
		cwd:           ws,
		scriptArgs:    scriptArgs,
		env:           stepEnv,
		stdin:         resolveEusStdin(req),
		stdout:        outLog,
		stderr:        errLog,
		handleSignals: false,
	})
	outLog.Flush()
	errLog.Flush()
	sender.emitEvent(id, "progress", "info", "finished ferrous-wheel eval", 1.0)
	return finalizeExecResult("eval", sourceDigestForStaged(staged, code), outLog.String(), errLog.String(), parseJSON, runErr, ctx, req.Secrets)
}

func invokeEusRun(ctx context.Context, sender *eusSender, id string, req eusInvokeRequest) eusResult {
	file, ok := eusConfigString(req.Config, "file")
	if !ok || strings.TrimSpace(file) == "" {
		return eusResult{
			Status: eusStatusDomainFailed,
			Error:  "missing required config 'file' (path)",
		}
	}
	scriptArgs, err := eusConfigStringList(req.Config, "args")
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}
	stepEnv, err := prepareEusStepEnv(req)
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}
	parseJSON, _, err := eusConfigBool(req.Config, "parse_json")
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}

	ws := resolveEusWorkspace(req)
	targetPath := resolveEusPath(ws, file)
	check, err := loadEusPolicy(ws, req.Config)
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}

	sender.emitEvent(id, "progress", "info", fmt.Sprintf("staging %s", filepath.Base(targetPath)), 0.1)
	staged, err := stageCLIInputWithOptions(targetPath, gobuild.Default, check, nil)
	if err != nil {
		return eusResult{
			Status: eusStatusDomainFailed,
			Error:  err.Error(),
		}
	}
	defer func() { staged.cleanup() }()
	emitWarningsAsEvents(sender, id, staged.warnings)

	sender.emitEvent(id, "progress", "info", fmt.Sprintf("running %s", filepath.Base(targetPath)), 0.5)
	outLog := newEusLogWriter(sender, id, "info", req.Secrets)
	errLog := newEusLogWriter(sender, id, "warn", req.Secrets)
	runErr := executeStagedWithOptions(staged, stagedExecOptions{
		ctx:           ctx,
		cwd:           ws,
		scriptArgs:    scriptArgs,
		env:           stepEnv,
		stdin:         resolveEusStdin(req),
		stdout:        outLog,
		stderr:        errLog,
		handleSignals: false,
	})
	outLog.Flush()
	errLog.Flush()
	sender.emitEvent(id, "progress", "info", "finished ferrous-wheel run", 1.0)
	return finalizeExecResult("run", sourceDigestForStaged(staged, targetPath), outLog.String(), errLog.String(), parseJSON, runErr, ctx, req.Secrets)
}

func invokeEusVerify(ctx context.Context, sender *eusSender, id string, req eusInvokeRequest) eusResult {
	if err := ctx.Err(); err != nil {
		return eusResult{Status: eusStatusInfraError, Error: fmt.Sprintf("fw.verify canceled: %v", err)}
	}
	strict, _, err := eusConfigBool(req.Config, "strict")
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}
	showTCB, _, err := eusConfigBool(req.Config, "tcb")
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}
	explain, _, err := eusConfigBool(req.Config, "explain")
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}
	proverMode, _ := eusConfigString(req.Config, "prover")
	normProver, pErr := validateProverMode(proverMode)
	if pErr != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: pErr.Error()}
	}
	overflowMode, _ := eusConfigString(req.Config, "overflow")
	normOverflow, oErr := ferrouswheel.NormalizeOverflowMode(overflowMode)
	if oErr != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: oErr.Error()}
	}

	verifyOpts := ferrouswheel.VerifyOptions{
		Strict:       strict,
		Prover:       normProver,
		Explain:      explain,
		OverflowMode: string(normOverflow),
	}

	code, hasCode := eusConfigString(req.Config, "code")
	pathCfg, hasPath := eusConfigString(req.Config, "path")
	codeSet := hasCode && strings.TrimSpace(code) != ""
	pathSet := hasPath && strings.TrimSpace(pathCfg) != ""
	if codeSet && pathSet {
		return eusResult{
			Status: eusStatusDomainFailed,
			Error:  "fw.verify accepts either config 'path' or 'code', not both",
		}
	}
	if !codeSet && !pathSet {
		return eusResult{
			Status: eusStatusDomainFailed,
			Error:  "fw.verify requires either config 'path' or 'code'",
		}
	}

	sender.emitEvent(id, "progress", "info", "verifying ferrous-wheel proof obligations", 0.3)

	var (
		reports    []verifyJSONFileReport
		summaryBuf bytes.Buffer
		proved     int64
		failed     int64
		unproved   int64
		anyFail    bool
		anyUnprove bool
	)

	tallyReport := func(label string, rep *ferrouswheel.ProofReport) {
		for _, it := range rep.Items {
			switch it.Status {
			case ferrouswheel.ProofProved:
				proved++
			case ferrouswheel.ProofDisproved:
				failed++
			default:
				unproved++
			}
		}
		if rep.HasFailures() {
			anyFail = true
		}
		if rep.HasUnproven() {
			anyUnprove = true
		}
		var tcb *ferrouswheel.TCBReport
		if showTCB {
			tcb = rep.TCB
		}
		reports = append(reports, verifyJSONFileReport{File: label, Report: rep, TCB: tcb})
		if explain {
			summaryBuf.WriteString(rep.FormatExplain())
		} else {
			summaryBuf.WriteString(rep.FormatSummary())
		}
		if showTCB && rep.TCB != nil {
			summaryBuf.WriteString(rep.TCB.FormatText())
		}
	}

	if hasPath && strings.TrimSpace(pathCfg) != "" {
		ws := resolveEusWorkspace(req)
		resolved := resolveEusPath(ws, pathCfg)
		targets, terr := collectVerifyTargets([]string{resolved})
		if terr != nil {
			return eusResult{Status: eusStatusDomainFailed, Error: terr.Error()}
		}
		if len(targets) == 0 {
			return eusResult{Status: eusStatusDomainFailed, Error: fmt.Sprintf("no .fw files found at %s", pathCfg)}
		}
		for _, target := range targets {
			if err := ctx.Err(); err != nil {
				return eusResult{Status: eusStatusInfraError, Error: fmt.Sprintf("fw.verify canceled: %v", err)}
			}
			sources := make(map[string][]byte, len(target.files))
			for _, f := range target.files {
				data, rerr := os.ReadFile(f)
				if rerr != nil {
					return eusResult{Status: eusStatusDomainFailed, Error: rerr.Error()}
				}
				sources[f] = data
			}
			var (
				rep  *ferrouswheel.ProofReport
				verr error
			)
			if target.isDir {
				rep, verr = ferrouswheel.VerifyPackage(sources, ferrouswheel.PackageVerifyOptions{
					VerifyOptions: verifyOpts,
					HasGoSiblings: dirHasNonTestGoFiles(target.dir),
				})
			} else {
				rep, verr = ferrouswheel.VerifySource(sources[target.files[0]], verifyOpts)
			}
			if verr != nil {
				return eusResult{Status: eusStatusDomainFailed, Error: verr.Error()}
			}
			if len(targets) > 1 {
				fmt.Fprintf(&summaryBuf, "==> %s\n", target.label)
			}
			tallyReport(target.label, rep)
		}
	} else {
		rep, verr := ferrouswheel.VerifySource([]byte(code), verifyOpts)
		if verr != nil {
			return eusResult{Status: eusStatusDomainFailed, Error: verr.Error()}
		}
		tallyReport("<eus:verify>", rep)
	}

	var payload any = reports
	if len(reports) == 1 {
		payload = reports[0]
	}
	reportJSON, jerr := json.MarshalIndent(payload, "", "  ")
	if jerr != nil {
		return eusResult{Status: eusStatusInfraError, Error: fmt.Sprintf("encode verify report: %v", jerr)}
	}

	passed := !anyFail && (!strict || !anyUnprove)
	status := eusStatusOK
	errMsg := ""
	if !passed {
		status = eusStatusDomainFailed
		if anyFail {
			errMsg = fmt.Sprintf("verification failed: %d disproved obligation(s)", failed)
		} else {
			errMsg = fmt.Sprintf("strict verification failed: %d unproved obligation(s)", unproved)
		}
	}
	evidence := sha256Digest("verify", string(reportJSON))
	sender.emitEvent(id, "progress", "info", "verification complete", 1.0)
	return eusResult{
		Status: status,
		Outputs: map[string]eusValue{
			"report":   eusStr(string(reportJSON)),
			"summary":  eusStr(summaryBuf.String()),
			"proved":   eusInt(proved),
			"failed":   eusInt(failed),
			"unproved": eusInt(unproved),
			"ok":       eusBool(passed),
			"evidence": eusStr(evidence),
		},
		EvidenceDigests: map[string]string{
			"verify": evidence,
		},
		Error: errMsg,
	}
}

func invokeEusTest(ctx context.Context, sender *eusSender, id string, req eusInvokeRequest) eusResult {
	ws := resolveEusWorkspace(req)
	target := ws
	if pathCfg, ok := eusConfigString(req.Config, "path"); ok && strings.TrimSpace(pathCfg) != "" {
		target = resolveEusPath(ws, pathCfg)
	}
	runFilter, _ := eusConfigString(req.Config, "run_filter")
	race, _, err := eusConfigBool(req.Config, "race")
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}
	verbose, _, err := eusConfigBool(req.Config, "verbose")
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}
	extraFlags, err := eusConfigStringList(req.Config, "flags")
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}
	testArgs, err := eusConfigStringList(req.Config, "args")
	if err != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
	}

	var goTestFlags []string
	hasJSONFlag := false
	for _, f := range extraFlags {
		if f == "-json" || f == "--json" {
			hasJSONFlag = true
		}
	}
	if !hasJSONFlag {
		goTestFlags = append(goTestFlags, "-json")
	}
	if verbose {
		goTestFlags = append(goTestFlags, "-v")
	}
	if race {
		goTestFlags = append(goTestFlags, "-race")
	}
	if strings.TrimSpace(runFilter) != "" {
		goTestFlags = append(goTestFlags, "-run", runFilter)
	}
	goTestFlags = append(goTestFlags, extraFlags...)

	stepEnv, envErr := prepareEusStepEnv(req)
	if envErr != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: envErr.Error()}
	}

	sender.emitEvent(id, "progress", "info", fmt.Sprintf("running ferrous-wheel tests in %s", filepath.Base(target)), 0.3)
	testOut := newGoTestJSONWriter(sender, id, req.Secrets)
	errLog := newEusLogWriter(sender, id, "warn", req.Secrets)
	srcDigest := dirFWSourceDigest(target)
	runErr := runFWTestWithOptions(ctx, target, goTestFlags, testArgs, stepEnv, testOut, errLog, false)
	testOut.Flush()
	errLog.Flush()
	stdoutText, passed, failed, skipped, failedTests := testOut.snapshot()
	sender.emitEvent(id, "progress", "info", "finished ferrous-wheel tests", 1.0)
	res := finalizeExecResult("test", srcDigest, stdoutText, errLog.String(), false, runErr, ctx, req.Secrets)
	if res.Outputs != nil {
		res.Outputs["passed"] = eusInt(passed)
		res.Outputs["failed"] = eusInt(failed)
		res.Outputs["skipped"] = eusInt(skipped)
		if len(failedTests) > 0 {
			list := make([]eusValue, len(failedTests))
			for i, name := range failedTests {
				list[i] = eusStr(name)
			}
			res.Outputs["failed_tests"] = eusValue{Kind: "list", List: list}
		} else {
			res.Outputs["failed_tests"] = eusValue{Kind: "list", List: []eusValue{}}
		}
	}
	return res
}

func invokeEusEmit(ctx context.Context, sender *eusSender, id string, req eusInvokeRequest) eusResult {
	if err := ctx.Err(); err != nil {
		return eusResult{Status: eusStatusInfraError, Error: fmt.Sprintf("fw.emit canceled: %v", err)}
	}
	code, hasCode := eusConfigString(req.Config, "code")
	pathCfg, hasPath := eusConfigString(req.Config, "path")
	codeSet := hasCode && strings.TrimSpace(code) != ""
	pathSet := hasPath && strings.TrimSpace(pathCfg) != ""
	if codeSet && pathSet {
		return eusResult{
			Status: eusStatusDomainFailed,
			Error:  "fw.emit accepts either config 'path' or 'code', not both",
		}
	}
	if !codeSet && !pathSet {
		return eusResult{
			Status: eusStatusDomainFailed,
			Error:  "fw.emit requires either config 'path' or 'code'",
		}
	}
	target, ok := eusConfigString(req.Config, "target")
	if !ok || strings.TrimSpace(target) == "" {
		target, _ = eusConfigString(req.Config, "format")
	}
	target = strings.TrimSpace(target)
	if target == "" {
		target = "go"
	}

	ws := resolveEusWorkspace(req)
	var (
		src      []byte
		filename = "<eus:emit>"
	)
	if hasPath && strings.TrimSpace(pathCfg) != "" {
		filename = resolveEusPath(ws, pathCfg)
		data, rerr := os.ReadFile(filename)
		if rerr != nil {
			return eusResult{Status: eusStatusDomainFailed, Error: rerr.Error()}
		}
		src = data
	} else {
		src = []byte(code)
	}

	sender.emitEvent(id, "progress", "info", fmt.Sprintf("emitting target %s", target), 0.4)
	var (
		emitted string
		eerr    error
	)
	switch {
	case target == "go":
		var warnings []ferrouswheel.Warning
		emitted, warnings, eerr = transpileSource(filename, src)
		emitWarningsAsEvents(sender, id, warnings)
	case target == "gsx":
		emitted, eerr = ferrouswheel.TranspileToGSX(src)
	case target == "selena":
		emitted, eerr = ferrouswheel.ExtractSelenaTarget(src, "wgsl")
	case strings.HasPrefix(target, "selena:"):
		emitted, eerr = ferrouswheel.ExtractSelenaTarget(src, strings.TrimPrefix(target, "selena:"))
	case target == "elio":
		emitted, eerr = ferrouswheel.ExtractElioTarget(src, "wgsl")
	case strings.HasPrefix(target, "elio:"):
		emitted, eerr = ferrouswheel.ExtractElioTarget(src, strings.TrimPrefix(target, "elio:"))
	default:
		return eusResult{
			Status: eusStatusDomainFailed,
			Error:  fmt.Sprintf("unsupported emit target %q (expected go, gsx, selena[:backend], or elio[:backend])", target),
		}
	}
	if eerr != nil {
		return eusResult{Status: eusStatusDomainFailed, Error: eerr.Error()}
	}

	outputs := map[string]eusValue{
		"code":   eusStr(emitted),
		"result": eusStr(emitted),
		"ok":     eusBool(true),
	}
	if outCfg, ok := eusConfigString(req.Config, "out"); ok && strings.TrimSpace(outCfg) != "" {
		outPath := resolveEusPath(ws, outCfg)
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
		}
		if err := os.WriteFile(outPath, []byte(emitted), 0o644); err != nil {
			return eusResult{Status: eusStatusDomainFailed, Error: err.Error()}
		}
		outputs["out"] = eusPath(outPath)
	}

	sender.emitEvent(id, "progress", "info", "emit complete", 1.0)
	return eusResult{
		Status:  eusStatusOK,
		Outputs: outputs,
		EvidenceDigests: map[string]string{
			"emit": sha256Digest("emit", target, emitted),
		},
	}
}
