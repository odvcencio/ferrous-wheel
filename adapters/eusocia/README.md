# Ferrous Wheel Adapter for Eusocia (`.eus` Combs)

Ferrous Wheel ships a built-in out-of-process adapter implementing Eusocia's
`eusocia.adapter/v1` NDJSON stdio protocol directly inside the `ferrous-wheel`
binary — no extra runtime or external dependencies required.

## Dialect & Kinds (`use fw`)

| Kind | Purpose | Key Attributes | Key Outputs |
| --- | --- | --- | --- |
| `fw.eval` | Execute inline `.fw` code | `code` (req), `vars`, `input`, `args`, `stdin`, `policy`, `parse_json` | `stdout`, `stderr`, `result`, `exit_code`, `ok`, `json` |
| `fw.run` | Run a `.fw` file or package dir | `file` (req), `vars`, `input`, `args`, `stdin`, `policy`, `parse_json` | `stdout`, `stderr`, `result`, `exit_code`, `ok`, `json` |
| `fw.verify` | Statically verify theorems/contracts/invariants | `path` xor `code`, `strict`, `prover`, `overflow`, `tcb`, `explain` | `report`, `summary`, `proved`, `failed`, `unproved`, `ok`, `evidence` |
| `fw.test` | Run `.fw` / `*_test.fw` tests via `go test -json` overlay | `path`, `run_filter`, `race`, `verbose`, `flags`, `args` | `stdout`, `stderr`, `result`, `exit_code`, `ok`, `passed`, `failed`, `skipped`, `failed_tests` |
| `fw.emit` | Transpile `.fw` to `go`, `gsx`, `selena[:backend]`, `elio[:backend]` | `path` xor `code`, `format`, `out` | `code`, `result`, `out`, `ok` |

### Runtime & Typed Step I/O

- Live `stdout`/`stderr` streams line-by-line as Eusocia `event` messages
  (`type: "log"`, secret values redacted as `[REDACTED]`), capped at 4 MiB per
  stream. Timeout errors include a redacted tail snippet and captured output.
- Compiler warnings are emitted as `type: "warning"` events instead of writing
  to raw stderr.
- Evidence digests hash actual `.fw` source bytes (sorted by relative path for
  directories), never just path strings.
- Child processes receive `FW_EUS_NODE_ID`, `FW_EUS_KIND`, `FW_EUS_WORKSPACE`,
  `FW_EUS_ARTIFACT_<NAME>`, `FW_EUS_INPUT`, `FW_EUS_VARS` (JSON map from `vars`),
  `FW_VAR_<KEY>` (top-level scalar entries from `vars`), and Eusocia `secrets`.
- In `.fw` scripts, the auto-imported `ops` package provides typed helpers:
  - `ops.StepVars()` / `ops.DecodeStepVars[T]()`
  - `ops.StepString(key)`, `ops.StepInt(key)`, `ops.StepBool(key)`
  - `ops.StepInput()`
  - `ops.StepEmit(v)`

> Note: Eusocia's local executor currently strips `stdin` port bindings before
> invoking external adapters, so pass inline stdin via the `stdin` attribute or
> upstream outputs via `vars` / `input`.

## Quick Start

1. **Generate a SHA-256-pinned lockfile** for your installed `ferrous-wheel` binary:

   ```sh
   # Portable (resolves "ferrous-wheel" via PATH on any machine/CI)
   ferrous-wheel adapter lock --portable > eusocia.adapters.lock

   # Or pin an explicit command name or absolute path
   ferrous-wheel adapter lock --command ferrous-wheel > eusocia.adapters.lock
   ferrous-wheel adapter lock > eusocia.adapters.lock
   ```

   To print the static schema manifest at any time (identical to
   [`adapter.schema.json`](adapter.schema.json)):

   ```sh
   ferrous-wheel adapter schema > adapter.schema.json
   ```

2. **Check** an `.eus` comb statically (never executes adapter code):

   ```sh
   eusocia check \
     --adapter-schema adapters/eusocia/adapter.schema.json \
     examples/eusocia/pipeline.eus
   ```

3. **Verify** the lockfile pin:

   ```sh
   eusocia adapters verify eusocia.adapters.lock
   ```

4. **Run** the comb:

   ```sh
   eusocia run \
     --adapter-schema adapters/eusocia/adapter.schema.json \
     --lockfile eusocia.adapters.lock \
     examples/eusocia/pipeline.eus
   ```

## Example

See [`examples/eusocia/pipeline.eus`](../../examples/eusocia/pipeline.eus) for a
complete comb with real step-to-step dataflow (`verify_script.proved` →
`inline_calc` → `run_script`, plus `unit_tests.passed` → `run_script`).
