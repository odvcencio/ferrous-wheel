# Changelog

## v0.12.0 — 2026-12-21

### Whole-Package & Next-Gen Prover

- **Whole-package verification (`proof_package.go`)**: Added `VerifyPackage(files, PackageVerifyOptions)` with deterministic sorted parsing, shared `TypeEnv` via `CollectTypesMulti`, cross-file `fnContractSpec` chaining and `structRefinementSpec` propagation, package-wide `erasedRequires` (only when `!HasGoSiblings && !DisableRequiresErasure`, zero escapes, and every call site across every file proved), cross-file transitive `locked` deadlock cycle detection (`verifyLockOrderingMulti`), `ProofItem.File` stamping, and merged `OverflowRisks` / `TCBReport`.
- **`len(xs)` bounds reasoning & slice index safety (`proof_engine.go`, `proof_ir.go`)**: Mapped `len(x)` and `len(a.b)` to canonical synthetic variables (`__fw_len_* >= 0`) with disequality sharpening (`len(xs) == 0` / `!= 0`), propagation across `make`/`append`/copy/return/callee contracts, and `bounds_check` obligations for slice indexing inside verified functions/loops.
- **Struct refinement invariant propagation**: Substitutes struct `where`/`invariant` clauses onto parameter fields (including `*S` after non-nil checks) across theorem, `ensures`, call/struct-literal, slice-bounds, overflow, and IR verification.
- **Piecewise case-splitting, `--prover`, & `--explain`**: Added interval bounds and path-splitting for `abs`, `min`, `max`, `clamp`, and ternaries; fixed SSA `IRPhi` predecessor domain lookup; added `VerifyOptions.Prover` (`builtin`/`auto`/`z3`/`cvc5`/`lean`) and `VerifyOptions.Explain` + `ProofItem.Trace` + `(*ProofReport).FormatExplain()`.

### Next-Gen `TypeEnv`

- **Embedded struct field & method promotion (`types.go`, `typeenv.go`, `typeenv_collect.go`, `typeenv_resolve.go`)**: Added `StructType.Embedded`, `StructType.TypeParams`, `FuncType.TypeParams`, and cycle-safe BFS `(*TypeEnv).AllStructFields` / `(*TypeEnv).AllStructMethods` (outer shadows inner, local + imported structs/interfaces, wired into `LookupFieldType` and `ResolveFieldAccess`).
- **Generic type & function instantiation**: Added immutable `SubstituteTypeParams(typ, subst)`, generic type-parameter collection across `struct`/`type_spec`/`func`/`fn`/`impl Box[T]`, instantiated field/method resolution on `*GenericType` (`Box[string].Value`, `Pair[int, string].Second`), and generic function call instantiation (explicit type arguments and inferred unification).
- **Full interface methods, defined types, aliases & `go/types` imports (`typeenv_collect.go`, `typeenv_imports.go`, `typeenv_context.go`)**: Extracted `interface_type` methods with cycle-safe embedded interface promotion, registered/unwrapped defined types and `type_alias` definitions (`MyMap`, `Handler`, `MyReader = io.Reader`), and enriched imported Go structs/interfaces with `Embedded`, `TypeParams`, and methods.

### CLI & LSP Frontier Integration

- **`ferrous-wheel verify` (`cmd/ferrous-wheel/main.go`)**: Added `--prover=MODE` (validated) and `--explain` (`FormatExplain()`) flags, and grouped directory verification via `VerifyPackage` (passing `HasGoSiblings: dirHasNonTestGoFiles(dir)`).
- **LSP (`cmd/ferrous-wheel/lsp.go`)**: Upgraded dot-completion (`appendStructFieldCompletions`) with promoted embedded fields/methods and instantiated generic struct fields/methods; added directory-cached `VerifyPackage` in `verifyDocLocked` (invalidated on `didOpen`/`didChange`/`didClose`/`didChangeConfiguration`) for live cross-file contract chaining and lock-order diagnostics, hovers, and inlay hints.

## v0.11.0 — 2026-12-20

### Verification Soundness, Policy Enforcement & TCB Hardening

- **Sound SSA joins & IR lowering (`proof_ir.go`)**: Replaced intersecting `copySSADiffFacts` joins with RPO traversal and sound widening (`joinBoundsDomains`: common edges with `max(w)` + intersected `neqs`). Added SSA-versioned `IRAssume`/`IRReturn`, accurate compound assignment handling (`+=`/`-=` deltas, fresh unknown for `*=`, `/=`, `%=`), fail-closed handling for loops/switches/defer/multi-LHS/field/pointer writes, strict `for` direction/update checks, and hardened `decreases` termination proofs (mutated measures, `0 <= measure(arg) < measure(param)`, unsigned underflow, named-arg matching, mutual recursion).
- **Fail-closed contract verification & prover safety (`proof_engine.go`, `proof_bv.go`, `proof_export.go`)**: Added `VerifyOptions.DisableRequiresErasure` (forwarded for multi-file packages), blocked `ensures` erasure when overflow obligations remain unproven under `bv64`/`checked`, failed closed on unmodeled constructs in `verifyFnEnsures`, fixed `walkIf` mutation invalidation, `if` initializers, self-ref rebinding, `selector_expression` field invalidation, and `erasedRequires` (`if` headers, `contract` nodes, closure reset, mutations, named args). Added checked `int64` math + `math/big` discriminant checks, guarded `th.goal != nil`, fixed `verifyWithExternalProver` format-based parsing (never treating Z3 `sat` as proved), escaped SMT-LIB2 strings, caught mutex self-deadlocks and transitive cycles, added `/`/`%`/`<<`/`>>`/`++`/`--`/compound assigns to `CheckExprOverflow`, range-checked BV literals, and fixed Lean 4 export operators.
- **TCB & static policy hardening (`proof_tcb.go`, `policy/policy.go`)**: Stopped `_`/`.` imports from overwriting `imports[key]` in TCB and expanded effect coverage (`//go:linkname`, `plugin`, `runtime/cgo`, `mmap_block`, `unsafe_cast`, `arena_block`, `packed_annotation`, `sql_query`, `fstring`/`shell_command` interpolations, `os.*`/`http.*`). Policy now scans `fstring`/`shell_command` interpolations, registers transpiler-injected implicit imports (`mmap_block` → `os`/`syscall`, etc.) before selector checks, blocks `ops.Output`/`ops.JSON`/`"C"`/`"plugin"`/`"runtime/cgo"`/`"net/textproto"`/`http.Dir`/`http.ServeFile`/`//go:linkname`/`//go:embed`, rejects non-clean `..` paths, and checks method-based `.Static(...)`.

### Transpiler, Concurrency, TypeEnv, Formatter & Lint Hardening

- **Logging, guards, caching & concurrency (`transpile*.go`)**: Added guarded block-exit flags (`_fwWithDone`, `_fwTimeDone`) and atomic `_fwlogDepth.Add` in `time`/`with` blocks; wrapped `guard`/`guard let` `where` and single-statement `else` in `withStatementHoist` + `guard let _` temp handling; hardened `memo`/`cached` (`defer` unlocks, comparable/generic checks, TTL-only eviction, `max<=0`/`ttl<=0`, `m_`/`f_` cacheID prefixes, singleflight panic propagation); fixed `parallel` single-var map key typing + worker panic propagation; hardened `_fwThrottleWait` clock ordering, `_fwBreakerDo` half-open probing, `_fwFanIn` nil/non-channel guards, file-scoped `throttleSiteID`, comment-skipping `emitConcurrent`, scoped `emitFanOut` (`_fanCount`), capped `_retryDelay`, nearest-callable `retryFailureStatement`, and `time.NewTimer` + `Stop()` in `select!`.
- **Memory, f-strings, `flags!` & grammar (`grammar.go`, `transpile_memory.go`, `transpile_scripting.go`, `transpile_script_extras.go`)**: Collapsed `log_config_callee`, added contextual `unsafe` and expanded contextual `match` slots (`GLR=0`); restored `filepath.Base(errSourceLabel)` for reproducible builds; scoped guarded `arena`/`mmap`, handled `struct_declaration` in `packedStructInfo`, and fixed `emitVectorize` loop vars; fixed f-string `debugPrefix` escaping, `\"` in `scanInterpolationEnd`, `splitFStringFormatSpec` (`?.`/`??`/postfix `?`), and template `?` validation; added cross-field `flags!` collision detection and single-eval defaults.
- **TypeEnv, lint & formatter (`types.go`, `typeenv_*.go`, `lint.go`, `format.go`)**: Added nil guards in `parseTypeString`/`Type.String()`/`MustResolve`; registered `interface_type` and pointer/interface aliases in `collectTypeSpec`; added `isSafeNavNilableTypeInEnv`; fixed `if_let_variant`, `resolveAtNode` scopes, multi-name `extractResultTypes`, comment-skipping `resolveBlockValueType`, and multi-result `pipeline_expression`. Added lexical block-scoped `analyzeScopedLetBindings`, multi-binding `let mut` grouping, root-target assignment tracking, `guard_let` `where` walk, `lambda_params` shadowing, `LintFix` autofixes (`unused-mut`, `unnecessary-safe-nav`, `redundant-try`), `LintContext.Root` + `ResolveAt`, comment preservation across all formatters, idempotent `fn_contract` formatting, and rune-based match-arm alignment.

### Polyglot DSLs, `web`, Playground & Security Hardening

- **GoSX, SQL, Selena & Elio (`embed_*.go`, `transpile_support.go`)**: Validated GoSX attribute names, blocked spread `on*` keys, sanitized URL attribute schemes, collapsed only allowlisted HTML boolean attributes, escaped raw `</`, handled whitespace-tolerant closing tags, prevented duplicate `Children` fields, and errored on component spreads; added SQL `--`/`/* */` comment lexing, `db:"col,omitempty"` tag splitting, unknown table/qualifier errors, `ORDER BY`/`HAVING` validation (including aggregate args), and string/comment-aware `QuestionSQL()`; fixed Selena `extends` defaults, typed `Pack()` defaults, `bool(false)` overwrite, `uint`/`uint32`/`int64`, `mat3` column padding, and Metal/GLSL parity; hardened Elio gather analysis, `DispatchGroups` overflow, `ValidateDispatch` zero-axis checks, `@workgroup` bounds, `consts`, and Metal buffer indices.
- **`web` & playground (`web/web.go`, `playground/`)**: Hardened `Static` with `os.OpenRoot`, added `srv.Close()` on `Listen` shutdown timeout, `http.ErrAbortHandler` re-panic, `MaxBodyBytes` on `FormValue` + 413/strict JSON in `Bind`, buffered `JSON()`, SSE `\r\n`/`\r` normalization, and `Vary: Origin` on non-wildcard CORS; non-root `USER fwplay` Dockerfile, scrubbed env + `CGO_ENABLED=0` + `GOPROXY=off` + 64 KiB output cap + opt-in-only unisolated execution, HTTP timeouts/413/concurrency cap, WASM `defer recover()`, and new WASM exports (`fwFormat`, `fwLint`, `fwEmitGSX`, `fwEmitSelena`, `fwEmitElio`, plus `fwVerify` options).

### Cross-Platform `ops`, `hostfs`, CLI, LSP & Release Pipeline

- **Self-contained Windows `ops` & `hostfs` (`ops/`, `hostfs/`)**: Added `ops/embed.go` and `hostfs/embed.go` for offline staging; rewrote `ops/process_windows.go` using stdlib `syscall.NewLazyDLL("kernel32.dll")` (removing `internal/winjob` and `golang.org/x/sys/windows` deps so offline Windows compilation works); fixed `uint`/`uint64` overflow checks, separate `Stream` stdout/stderr mutexes, `hostfs.Glob` pattern cleaning, and `hostfs.Walk` `SkipDir` propagation.
- **CLI, cache, watch & LSP (`cmd/ferrous-wheel/`, `editor/vscode/`)**: Added ldflags-stampable `var version`, `materializeEmbeddedRuntimePackages` (`web`/`ops`/`hostfs`, `go 1.25.0`), `build .`/`.exe` naming, unified `eval`/`-e` `--cwd`/`--policy`, `lint --fix`, `init [dir]`, `fw-cache-v2` hashing, per-dir `Result`/`Option` + `*_test.fw` imports + flag ordering in `test`, process-group/`winjob` async `run --watch`, atomic mode-preserving writes, case-insensitive bounded LSP `Content-Length`, UTF-16 ↔ UTF-8 + CRLF handling, Windows URI normalization, `textDocument/codeAction`, `textDocument/inlayHint`, cached `verifyDocLocked`, live `overflowMode` config forwarding from VS Code, and updated TextMate grammar/snippets.
- **Release tooling (`.github/workflows/release.yml`, `scripts/install.sh`, `action.yml`)**: Added SHA-pinned tag-triggered 6-platform GitHub Release workflow, strict `FW_REPO`/`FW_VERSION`/64-hex `SHA256SUMS` validation and fail-closed downloads in `install.sh` (with Windows `.zip`/`.exe`), and `cygpath -w` normalization in `action.yml`.

## v0.10.0 — 2026-12-20

### Ergonomic & CI Portability Upgrades

- **Command literal postfix spread & `.JSON(&dst)`**: Added Go-style postfix `{args...}` slice splicing alongside `{...args}` (still rejecting spread interpolations inside quotes) and overloaded 1-arg `cmd.JSON(&dst)` (including fluent chains and postfix `?`) to lower to `cmd.Decode(&dst)` returning `error`, while preserving 0-arg `cmd.JSON() (map[string]any, error)`.
- **Automatic kebab-case CLI aliases in `flags!`**: Both snake_case and camelCase/acronym names (`dryRun`, `skipLocalGate`, `httpURL`, `extraTags`) now expose kebab-case primary flags (`--dry-run`, `--skip-local-gate`, `--http-url`, `--extra-tags`) while keeping the original identifiers as deduplicated aliases (including repeatable `[]string` flags).
- **Contextual `match` keyword**: `match` is now accepted as an identifier in variable declarations (`match := ...`, `let match = ...`, `var match`), parameters (`fn f(match: string)`, `func g(match string)`), struct/selector fields (`b.match`), `for ... in` loop bindings, and expressions alongside `match expr { ... }` (`GLR=0`).
- **Top-level `guard ... else { return err }` in script mode**: Script-mode error-flow wrapping now detects top-level value `return` statements (stopping at nested function/lambda boundaries) and wraps the script in `_fwScript() error`, printing errors to stderr and exiting `1`.
- **CI portability**: Added `ferrous-wheel emit --go`, pinned POSIX installer `scripts/install.sh` (`SHA256SUMS` verification + `--from-source` fallback), composite GitHub Action `action.yml`, and an **Idiomatic ops script dialect & CI portability** guide in `README.md`. Updated `verify --help` to list `--tcb`, `--bv64`, and `--overflow=MODE`.

### Verification Soundness, Overflow Modeling, SSA IR, & TCB Report

- **Honest `decide` soundness (`ProofBounded`)**: Non-boolean `by decide` now reports `ProofBounded` (`≈ bounded-tested`) instead of `ProofProved`. `verify --strict` and `TranspileWithOptions{StrictProofs: true}` fail on bounded-only obligations; LSP emits Warning (severity `2`) diagnostics and `bounded-tested` hover badges.
- **Exact-clause `ensures` & unexported `requires` erasure + inter-procedural chaining**: `isEnsuresProved` matches exact byte spans (`StartByte`/`EndByte`, falling back to `(Line, Col)`); unexported top-level helpers with ≥1 in-file call site, zero escapes, and all call-site preconditions `ProofProved` erase runtime `requires` panics; `verifyFnEnsures` checks callee `requires` and assumes callee `ensures` at call sites.
- **Machine-integer bit-width & overflow modeling (`proof_bv.go`)**: Added `IntWidth`/`LookupIntWidth` across Go signed/unsigned integer types, `math/big` interval overflow checking (`CheckExprOverflow`/`CheckFnOverflow`), `OverflowMode` (`unbounded-Z`, `bv64`, `checked`), concrete wraparound counterexamples, and CST-driven `ExprToSMTLIB2BV`.
- **Pure-Go SSA verification IR, loop invariants, & termination (`proof_ir.go`)**: Added `decreases_clause`, `loop_invariant_clause`, and `invariant_statement` (`GLR=0`), SSA CFG lowering with `phi` nodes (`LowerFnToIR`), `boundsDomain`-driven loop invariant and `decreases` termination checks (`VerifyIRFunction`), and `VerifyFnEnsuresViaIR` fallback for multi-branch reassignments.
- **Unified TCB / Explicit Assumptions Report (`proof_tcb.go`)**: Added `BuildTCBReport` with alias-aware AST scanning for `process`, `network`, `filesystem`, `external_import`, `unsafe`, `reflect`, `raw_shell`, and `cgo` effects, plus explicit assumption entries. Exposed via `ferrous-wheel verify --tcb` and `"tcb"` in `verify --json`.
- **Proof export portability (`proof_export.go`)**: Extended `verify --export-lean` / `--export-smt` via `ExportAllProofArtifacts` to export `theorem`s, `fn` contracts (including `impl` blocks), and `struct` invariants in Lean 4, unbounded-`Int` SMT-LIB2, and `QF_BV` (`(_ BitVec W)`) SMT-LIB2.

### CLI Ergonomics, Out-of-Tree Staging, & Ops Helpers

- **`--help` / `-h` / `help` support across the CLI**: `ferrous-wheel --help`, `-h`, `help [command]`, and `-h`/`--help` on every subcommand (`run`, `eval`, `test`, `build`, `package`, `emit`, `verify`, `fmt`, `lint`, `cache`, `lsp`) now print help to stdout and exit `0` (`run` still forwards `-h`/`--help` to scripts when placed after `<file.fw|dir>`).
- **Direct script arg forwarding in `run` (no mandatory `--`)**: `ferrous-wheel run scripts/deploy.fw rollback --dry-run` forwards `rollback --dry-run` directly to the script (`--` remains optional). Unknown runner flags before the script path fail with an explicit flag error.
- **Flexible `ferrous-wheel test` flag ordering**: Go test flags can appear before the target (`ferrous-wheel test -v scripts`), after the target, or after `--`, with automatic handling for two-token flags like `-run`, `-skip`, `-timeout`, `-count`, and `-tags`.
- **Zero in-repo staging directories**: Single-file script runs/builds (`stageTempProject`), directory builds (`stageFWPackageWithPolicy`), and tests (`runFWTest`) stage strictly under `$TMPDIR` using Go `-overlay` virtual paths (`./.ferrous-wheel-stage`), inheriting parent `go.mod` dependencies without creating `.ferrous-wheel-build*` or `.ferrous-wheel-test-*` directories inside the repository.
- **Ops JSON & process helpers**: Added `.Stream()`, `.Tee()`, `.Combined()`, `.JSON()`, `.Dig(path...)`, `.DigString(path...)`, and `.DigInt(path...)` on ``$`...` `` commands (with LSP completions and `TypeEnv` resolution), plus `ops.Dig`, `ops.DigString`, `ops.DigInt`, `ops.DigBool`, `ops.DigSlice`, and `ops.DigMap` for clean nested JSON traversal without pointer-escaping boilerplate.

## v0.9.1 — 2026-12-08

### Script ergonomics fixes

- **`?` on any call that returns an error**: `call()?` as a statement now works for a function or method of a local `.fw` package and for a closure. These are callees whose result types the compiler does not resolve, and it used to emit `_, err := call()`, which the Go compiler rejects when the call returns only an error. Resolved callees keep the direct lowering and its compile-time checks. An unresolved callee whose last result is not an error stops the script with a message that names the type.
- **`lint` and `fmt` agree with `run`**: `ferrous-wheel lint` also runs the transpiler's checks, so it reports the parse errors and other errors that `run` and `emit` report, and exits 1. It accepts directories. `fmt` reports a parse error and exits 1; it no longer passes or rewrites a file that does not parse, and it continues with the remaining files. `Lint` and `Format` return a `*ParseError` for such source.
- **Keyword used as a name**: a parse error on or right after a Ferrous Wheel keyword adds a hint, for example `"guard" is a Ferrous Wheel keyword. If it is a variable or parameter name here, rename it.`
- **`unused-mut`**: `n++`, `n--`, `&n` and `for n = range xs` count as writes. The rule no longer advises `let` for a binding that the script changes in one of these ways.
- **Script error variable and line numbers**: a script can declare its own top-level `err` together with `?` (`_, err := os.Stat(path)` failed with "no new variables"). Go compile errors and panic traces in a script body name the line of the statement.
- **Single-file scripts import local `.fw` packages**: `run file.fw` and `build file.fw` transpile the local `.fw` packages that the script imports. `package file.fw` refuses such a script and asks for the directory.
- **`Result` and `Option` in more than one package**: each package of a directory build that uses `Result` or `Option` gets its own definition. Before, only the first package did, and the others failed with `undefined: Result`.
- **`ferrous-wheel version`** (also `--version`) prints the release the binary was built from.

### Validation, Proofs, & Embedded Polyglot DSLs

- **Power-Tool Wave 2 (Formal Proof Layer, Embedded SQL Simulator, GoSX, Selena, & Elio)** — see [examples/polyglot_verified.fw](examples/polyglot_verified.fw):
  - **Lean / Bend2-Style Proof & Contract Layer**: Added `theorem ... [requires ...] proves ... by <tactic>` declarations (`truth_table`, `algebra`, `bounds`, `decide`, `auto`, plus `lean`/`z3` SMT-LIB2 & Lean 4 export), `requires`/`ensures` function contracts with proof erasure for statically proved postconditions and runtime guards otherwise, refined struct `where`/`invariant` clauses generating `Validate() error` (auto-invoked by `web.Bind[T]`), compile-time call-site / struct-literal contract checks, and inter-procedural `locked` deadlock cycle detection.
  - **Embedded SQL + Live Hover Result Simulator**: Added `schema! { table ... { col: type, pk, fk: "..." } }` declarations and `sql`...`` / `sql"..."` parameterized queries (`_fwSQLQuery` with `$1..$N`, `.QuestionSQL()`, `.Query`, `.QueryRow`, `.Exec`), compile-time schema/struct column validation, and an LSP hover simulator rendering Markdown query plans and sample result tables.
  - **Embedded GoSX (`component` / `island` / `gsx`...``)**: Pure-Go GSX parser and HTML-escaped `_fwGSXNode` compiler supporting synthesized `*Props` structs, `//gosx:island`, `{...}` FW expression & list-comprehension holes, LSP skeleton previews, and `ferrous-wheel emit --gsx` native `.gsx` output.
  - **Embedded Selena (`selena`...``) & Elio (`elio`...``)**: Pure-Go Selena material parser with exact std140 uniform packing (`Pack()`), WGSL/GLSL/Metal/GLES emitters, and LSP layout previews; pure-Go Elio compute kernel parser with duplicate-slot validation, WebGL2 Gather-eligibility analysis, `DispatchGroups`, WGSL/GLSL/Metal compute emitters, and LSP hover cards.
  - **CLI & LSP Integration**: Added `ferrous-wheel verify [--strict] [--json] [--export-lean DIR] [--export-smt DIR] <file.fw|dir>...`, `ferrous-wheel emit [--gsx|--selena[=target]|--elio[=target]] <file.fw>`, rich Markdown LSP hovers across `schema!`, `sql` (with local binding resolution), `selena`, `elio`, `gsx`, `component`, and `theorem`/`requires`/`ensures`, polyglot dot-completions + `TypeEnv` member/component resolution, `web.Context.Component(...)`, `lint` tracking of `sql`/`gsx` `{...}` reads, and LSP proof diagnostics.

### Webserver, systems, & concurrency ergonomics

- **Power-Tool Wave 1 (`memo`/`cached`, `parallel`, `concurrent(...)`, durations/sizes, command pipes, regex `match`, `guard let ... where`)**:
  - Added `guard let [mut] ... where <cond> else ...` predicates for both plain bindings and variant/nilable unwraps (see updated [examples/webserver.fw](examples/webserver.fw)).
  - Added first-class decimal duration literals (`ns`, `us`, `µs`, `ms`, `s`, `m`, `h`, `d`, including fractional values like `1.5s`) and uppercase binary byte-size literals (`B`, `KB`, `MB`, `GB`, `TB`, `KiB`..`TiB`), with native duration support in `retry delay` and `breaker cooldown`.
  - Added compiler-owned `memo` and `cached(ttl:, max:, singleflight)` modifiers for functions and `impl`/`locked impl` methods — with `sync.RWMutex` + lock-free recursive execution, panic-safe singleflight request coalescing, capacity/TTL eviction, pointer-receiver isolation, and success-only caching for `(T, error)` and `Result[T]`.
  - Added bounded order-preserving `parallel([N]) [... for ...]` comprehensions and value-returning `concurrent(a, b, ...)` tuple expressions supporting nested `?` error propagation alongside full `-race` safety.
  - Added argv-safe native OS command pipelines (``$`...` | $`...` `` wired via `os.Pipe()`, zero `/bin/sh`, portable `pipefail`, `--policy` `denyProcess` enforcement).
  - Added transpile-time-validated, deduplicated package-hoisted regex literals (``r`...` ``) with named capture binding + guards inside `match` arms (see [examples/powertool.fw](examples/powertool.fw)).
- **`guard let` early-exit unwrapping**: Bind `Some(v)`, `Ok(v)`, `Err(e)`, enum variants, map comma-ok lookups (`m[k]`), `Option[T]` identifiers, and nilable pointers with `guard let [mut] ... else ...`, integrated with `TypeEnv` scoping and immutability/shadowing lints.
- **Implicit `fn` tail returns & contextual `None()`/`Err(e)`**: `fn` blocks ending in a value expression return it automatically, bare `None()` / `Err(e)` infer type parameters from enclosing `fn`/`match`/`return` expectations, and `Option[T]`/`Result[T]` gain `.UnwrapOrElse(...)` and `.OkOr(err)` with full method type resolution.
- **First-class `struct` declarations**: `struct Name[T] { Field: Type \`tag\` }` lowers to standard Go structs cleanly at package or local scope.
- **`locked fn` and `locked impl`**: Automatic lock/unlock guards with `self` -> `RLock`/`defer RUnlock`, `mut self` -> `Lock`/`defer Unlock`, auto-synthesized `sync.RWMutex` when no explicit mutex field exists, package-level `sync.Mutex` for standalone `locked fn`, pointer-receiver enforcement, and compile-time self-deadlock rejection.
- **Imported method typing & contextual lambdas**: `TypeEnv` now indexes exported methods on Go named and interface types (`NamedType.Methods` / `InterfaceType.Methods`), enabling chained imported single-`error` `or` handling, typed `fn(w, r)` / `fn(c)` lambdas in Go `http` and `web` APIs, `?` inside `error`/`Result`-returning lambdas, and implicit tail-expression returns.
- **Zero-dependency `web` micro-package**: Auto-imported `m31labs.dev/ferrous-wheel/web` with `App`/`Group` routing, `Context` helpers, `web.Bind[T]`, `WithCORS`/`CORS`, `BearerAuth`, `Timeout`, `Static`/`StaticFS`, `SSE`, `Redirect`, structured JSON `HTTPError` responses, panic recovery, `log/slog` request logging, `SIGINT`/`SIGTERM` graceful shutdown, offline standalone script embedding, `--policy` `denyNetwork` coverage, and [examples/webserver.fw](examples/webserver.fw).
- **Compiler fixes**: Fixed void statement-position `match` arm fall-through (`emitMatch`), `let _ = expr` emitting `_ = expr`, and Go `append`/`make`/`new` builtin type resolution.

## v0.9.0 — 2026-12-07

### Scripting ergonomics & CLI runner

- **Script mode & CLI shorthand**: `#!` shebangs, implicit `package main` with top-level statements (`_fwScript()`), auto-imported Go stdlib + `ops`/`hostfs` packages (including inside `f"..."` and ``$`...` `` templates), top-level `?`/`defer!`, and direct `ferrous-wheel <script.fw> [args]` execution.
- **Content-addressed binary cache & one-liners**: `run` and direct script execution cache compiled binaries by content, `go.mod`/`go.sum`, local module imports, and Go toolchain version (`FW_CACHE_DIR`, `FW_NO_CACHE=1`, `ferrous-wheel cache dir|clean`). Added `ferrous-wheel -e` / `eval` one-liners and stdin support (`run -`, `emit -`).
- **Argv-safe command templates**: ``$`git -C {dir} status` `` and `$"..."` tokenize into discrete `argv` arrays (never invoking `/bin/sh`) with `{...slice}` arg spreading, chainable `.Cwd`/`.Env`/`.StdinString`/`.Timeout`, execution helpers (`.Text`, `.Lines`, `.Bytes`, `.Raw`, `.Decode`, `.Run`, `.Quiet`, `.Ok`, `.Output`), and `?` / `or` shorthands.
- **Declarative `flags! { ... }` blocks**: Typed CLI flags (`bool`, `string`, `int`, `int64`, `uint`, `uint64`, `float64`, `time.Duration`, repeatable `[]string`) with defaults, `short:` aliases, snake-to-kebab naming, and automatic `verbose`/`quiet` log-level hookup.
- **`fn` declarations, defaults, named args & `impl` self**: `fn add(a: int, b: int = 10) -> int => a + b`, `fn main { ... }`, `fn main() -> error`, named arguments, `self`/`mut self`/`Self` in `impl` blocks.
- **Collections, destructuring, ranges & membership**: `[a, b]` / `map{k: v}` literals, typed `map{k: v for ... in ... if ...}` comprehensions, `let { Field: alias }` and `let [head, ...rest]` destructuring, inclusive `..=` ranges, indexed ranges/comprehensions, and `in` / `!in` membership.
- **Native `Result[T]` / `Option[T]` & pattern matching**: `?` / `try` unwraps `Result[T]` into `Result[U]` or `error`-returning functions, `Result[T].UnwrapErr()`, `match` supports `Ok(v)`/`Err(e)`/`Some(v)`/`None` plus `|` multi-pattern arms (`".go" | ".fw" => ...`), and `if let` supports variant destructuring (`if let Some(v) = opt`, `if let Blue(n) = c`).
- **Native `.fw` tests & watch mode**: Added `ferrous-wheel test [dir|file_test.fw] [go test flags...]` (transpiling `.fw` + `*_test.fw` via Go overlay) and `ferrous-wheel run --watch`.
- **Policy hardening, LSP & editor parity**: Hardened `--policy` to check ``$`...` `` command templates, script-mode auto-imports, and `mmap file` blocks. Added LSP `textDocument/formatting`, local variable / `_fwCmd` / `color.*` / script auto-import completions, and accurate diagnostic line/column ranges. Updated VS Code TextMate grammar, fixed outdated snippets, refreshed Playground examples + WASM, pruned unused `field_name_list` grammar rule (`GLR=0`, zero warnings), and removed stale tracked binaries from the repo root.
- **Lambdas, pipelines, error flow & `match`**: 0-arg `fn() 42`, `fn(x) => expr`, pipeline `_` placeholders & lambda inference, inline `expr or fallback` / `expr or err => handler`, statement-level `?` hoisting + single-`error` `?`, safe method calls `obj?.Method(...)`, upgraded `match` (newline arms, `_`, binders, enum destructuring, block & void arms).
- **Rich f-strings & logging**: raw multiline ``f`...` ``, escaped quotes, `{{`/`}}`, automatic `%%` escaping, format specifiers (`{ratio:.2f}`), Python-style debug shorthand (`{count=}`), non-reserved `color.*` callees, and wired-up `log.config!` `format: .json`/`.pretty` and `time: .relative`/`.wall`/`.none` options (plus `FW_LOG_FORMAT`).

## v0.8.0 — 2026-09-24

### Operations and host files

- Add typed process specs with argument arrays, working directories,
  environments, input, output modes, timeouts, cancellation, exit codes, and
  redacted audit records. Add SSH quoting, Git and GitHub wrappers, and JSON
  pointer queries.
- Add rooted file operations, temporary directories, atomic writes, bounded
  walks and globs, locks, symlink checks, and a dry-run effect log.

### Build and validation

- Load a verified embedded grammar at startup. Add a generator check for the
  tracked artifact. Reject malformed generated Go with a source diagnostic.
- Restore Linux race tests in CI. Add macOS and Windows CLI contracts, a WSL
  path and PowerShell handoff contract, and Go compilation checks for the fuzz
  corpus.

### Core diagnostics

- Improve type inference for multi-name declarations, imports, constants,
  selectors, and recursive types. Add contract tests for these cases and for
  lint and concurrent rewrite diagnostics.

### Reproducible packages

- Add `package` with exact compiler and Go executable checksums and a Go
  version check. It writes CGO-disabled target binaries and a checksum
  manifest to a new output directory.

### Directory packages

- `run`, `build`, and `package` now accept a directory of `.fw` files as one
  package. A `file.fw` input keeps its single-file behavior.
- Directory builds follow local imports in the nearest Go module. Go sees
  generated files at their source paths, so `go:embed` uses adjacent assets.
- Directory package manifests use schema 2 and list the source files and
  their hashes. File package manifests keep schema 1.
- Import cycles now report the source file and line before Go compilation.

### Static build policy

- `run`, `build`, and `package` accept `--policy FILE` to check agent-run `.fw`
  source before staging, compilation, or execution.
- A denial reports the source file, line, and column. Directory input checks
  every reachable `.fw` file. File input checks only the named file.
- Package manifests record the policy file hash as `policySHA256`.

## v0.7.1 — 2026-09-23

- The README now runs the pinned compiler binary directly. The earlier
  `go run` example masked nonzero script exit codes and added an error line.

## v0.7.0 — 2026-09-23

### Run command

- `run` now passes arguments after `--` to the program without changing them.
- `run` now starts the program in the caller's working directory. Before this
  change, it started the program in a temporary staging directory. Set
  `--cwd DIR` when the program needs another directory. Give files that the
  program creates an explicit path if they used the temporary directory.
- `run` now returns the program's exit code. It prints one error line when
  the program exits with a nonzero code.
- On Unix, `run` forwards SIGINT and SIGTERM to the program's process group.
  On Windows, it sends console break for interrupt and ends the process job
  for termination. It stops remaining descendants when the program exits and
  removes the staging directory.

### Retry

- `retry` now returns the last error when it exhausts all attempts in a
  function with an error result. It panics with that error in a function
  without an error result. A count of zero fails before the body runs.
- `retry` no longer waits after its last attempt. Add `context ctx` to stop
  before an attempt or during backoff.

## v0.6.0 — 2026-07-17

Stabilization pass: seven parser/transpiler correctness bugs found by an
external evaluation, each of which previously produced silently-wrong or
non-compiling output with no diagnostic. All fixed with regression tests;
where a full grammar-level fix wasn't feasible without giving up a rarely
used piece of Go syntax, the trade-off is documented below and the failure
mode is now a clear error instead of silent corruption.

### Range lexing (`0..10` without spaces)

- `for i in 0..10` (no space around `..`) now parses correctly as a range.
  Previously the lexer's longest-match rule preferred the digit-dot float
  form (`0.`) over the range operator, since Go's float grammar allows a
  bare trailing decimal point with nothing after it (`1.` is a valid Go
  float64 literal).
- Fix: ferrous-wheel's `float_literal` now requires at least one fraction
  digit or an exponent when it ends in a bare `.` — matching the same
  design choice Rust and Kotlin's grammars make, and for the identical
  reason (disambiguating from range syntax). `1.5`, `.5`, `1.5e10`, and
  `1.e10` are all still valid; a lone trailing `1.` with nothing else is
  the one piece of Go float syntax given up. See README for the documented
  trade-off.

### Range comprehensions

- `[x*x for x in 0 .. 5]` now desugars to a real counting loop
  (`for x := 0; x < 5; x++`), matching what `for i in 0..10` already did.
  Previously the comprehension lowering called the generic range emitter,
  which only knows how to produce a `/* range 0..5 */` comment placeholder
  (meant for `for-in` to special-case, not to be emitted directly) —
  producing generated Go that didn't parse.
- A range expression used anywhere *other* than a `for-in` iterable or
  comprehension source (e.g. as a bare value, or as an index/subscript like
  `arr[0..2]`) is now a clear transpile error instead of the same broken
  comment placeholder — Go has no range value usable in an arbitrary
  expression position, so there's no valid translation to fall back to.

### Precise parse-error locations

- Parse errors now report `file:line:col`, a short description, and a
  source excerpt with a caret — for every ERROR/MISSING node found (capped
  at 5) — instead of a single generic "parse errors in ferrous-wheel
  source" with no location at all.
- The same treatment applies to "unparsed text" recovery garbage (e.g.
  `package mx n`) and to two new categories of validation: a `.fw` file
  missing (or not leading with) a `package` clause, and a Go reserved
  keyword used where an identifier is expected (e.g. `package func`).

### Silent let-swallow

- `let x =` followed immediately by a newline no longer silently absorbs
  the next statement into the initializer with zero diagnostics (e.g.
  `let x =\nfmt.Println(x)` used to transpile to `x := fmt.Println(x)`,
  discarding the assignment and using `x` in its own initializer).
- New `let-swallow` lint rule (error severity, blocks transpilation):
  flags any `let`/`let (a, b)` declaration whose initializer expression
  starts on a different source line than the `=` token.

### Fuzz testing in CI

- `go test -fuzz=FuzzTranspileProducesParsableGo -fuzztime=60s` now runs in
  CI as a `fuzz-smoke` job (matching the convention used in sibling repos
  like graft), on top of the existing unit test and lint jobs.
- The bounded fuzz run surfaced several more instances of the same root
  cause underlying the bugs above — cases where the parser accepts and
  silently drops or mis-tokenizes a byte that has no valid meaning at that
  position, instead of erroring — and each is now fixed with a
  regression-seeded corpus entry: an empty/garbage-only source file, digits
  silently dropped between a keyword and an identifier that can't start
  with one (`package 0A`, `func A()0A`, `08%0`), non-Go control bytes
  treated as insignificant whitespace (vertical tab, form feed) or as a
  statement terminator (a raw NUL byte), garbage floating alone in an
  otherwise-empty or already-terminated block (`{#}`, `{0\n#}`, `{#0}`), a
  `package` clause that exists but isn't the file's first declaration, and
  an int literal followed by a bare `.` being misread as a selector
  operand (`0.A0`) as a side effect of the range-lexing fix above.

### Docs

- README: documented the `color.` package-vs-builtin-call-syntax gotcha and
  the existing logging DSL section is unchanged (already present).
- README: corrected "10 built-in lint rules" to the current count (see
  below) — it was already stale before this pass (18 rules registered in
  `lint.go` versus 10 documented), and this release adds one more
  (`let-swallow`), so the count is now accurate.
- `register/register.go`'s intended consumer-side wiring (blank-importing
  it from `gts`/editor tooling so `.fw` is discoverable) is verified
  working end-to-end from ferrous-wheel's side; see the report from this
  stabilization pass for exactly what's still needed on the consumer side
  (a cross-repo change, not made here).

## v0.5.0 — 2026-06-24

- **Grammar-free core**: `gotreesitter` bumped to v0.19.1, and the
  `grammars.RegisterExtension` call that makes `.fw` discoverable by
  registry consumers (editors, `gts`) moved out of the ferrous-wheel core
  into a new opt-in `m31labs.dev/ferrous-wheel/register` subpackage. The
  core transpiler (`transpile`, `format`, the grammar DSL) no longer links
  the ~200-grammar, ~22MB `gotreesitter/grammars` registry; only code that
  wants `.fw` registered blank-imports `.../ferrous-wheel/register` and
  pays for it.
- MIT License added.

## v0.4.0 — 2026-05-25

- **Breaking**: module path migrated from `github.com/odvcencio/ferrous-wheel`
  to `m31labs.dev/ferrous-wheel`. All imports, the CLI, and the playground
  updated accordingly.

## v0.3.1 — 2026-04-14

- `ferrous-wheel run`/`build` now inherit the enclosing Go module's
  `go.mod` (including `replace` directives) when a `.fw` script lives
  inside one, instead of always generating an isolated stdlib-only temp
  module — lets scripts import third-party packages the host project
  already depends on.
- Fixed a SIGSEGV when transpiling an untyped top-level `const`/`var`
  declaration (`const Greeting = "hi"` with no explicit type): the CST
  field lookup for the (absent) type annotation returned nil and got
  dereferenced unguarded.

## v0.3.0 — 2026-04-09

Logging and color DSL.

- Level-based `log.info(...)`/`log.warn(...)`/`log.error(...)` (etc.)
  statements transpiling to a `log/slog` backend with a pretty-printing
  handler.
- `with { ... }` blocks for scoped logger attributes, `time { ... }` blocks
  for duration-tracked, tree-drawing-prefixed logging.
- `log.config!(level: .info, time: .relative, format: .pretty)` top-level
  directive.
- `color.red(...)`/`color.bold(...)`/etc. styled-output expression helpers.
- F-strings accepted as log message arguments.
- Eight new lint rules for the logging DSL: `bare-error`, `bare-fatal`,
  `debug-no-attrs`, `time-empty-block`, `with-no-logs`, `with-single-log`,
  `nested-time-same-name`, `log-in-hot-loop`.
- Log level/block command keywords disambiguated as identifiers to avoid
  colliding with user identifiers of the same name.

## v0.2.0 — 2026-04-05

Six new features closing the ergonomic gap with typed-language transpilers.

### Immutable bindings

- `let` bindings are now immutable by default — reassignment is a hard compile error
- `let mut` opts into mutability for bindings that need reassignment
- `if let` bindings are immutable (no `mut` variant)
- Go-native `:=` and `var` remain unrestricted (backwards compatible)
- Compiler-generated temporaries bypass mutability tracking

### If-expressions

- `if`/`else` in expression position transpiles to an IIFE
- Supports `else if` chains and nested if-expressions
- `else` branch is required (compile error if missing)
- `try`/`?` inside branches is disallowed (would escape the IIFE)
- Branch types are unified; falls back to `interface{}` only when unification fails

### Postfix `?` error propagation

- `expr?` strips the error from `(T, error)` and propagates on failure
- Coexists with prefix `try` — both syntaxes supported, no deprecation
- Works in `let`, `:=`, `=`, and standalone expression contexts
- Validates enclosing function returns `error`
- `??` (null coalesce) and `?.` (safe navigation) remain unambiguous via token priority

### Source formatter

- `ferrous-wheel fmt` command formats `.fw` source files
- CST-preserving: adjusts whitespace without regenerating from AST
- Normalizes `let`/`let mut` spacing, aligns match arm `=>` arrows
- Preserves comments and intentional line breaks
- `-w` flag writes in-place, `--check` flag exits 1 if unformatted (CI)
- Idempotent: formatting twice produces identical output

### Lint framework

- 10 built-in rules across three severity levels (Error, Warning, Info)
- Two rule interfaces: `NodeLintRule` (per-node) and `ScopeLintRule` (whole-scope analysis)
- Runs automatically before transpilation — errors block, warnings report
- `ferrous-wheel lint` command for standalone checks
- LSP integration: diagnostics published with proper severity mapping
- Rules: `unused-let`, `unused-mut`, `empty-match`, `unreachable-match-arm`, `missing-else-if-expr`, `redundant-try`, `shadowed-let`, `empty-block`, `unnecessary-safe-nav`, `unreachable-after-guard`

### Bidirectional type inference

- Constraint-based inference with `TypeVar` and substitution solving
- Checking mode: expected types push down into sub-expressions
- Synthesis mode: types inferred bottom-up from leaves
- Lambda parameters inferred from call-site context (`Map(items, fn(x) x * 2)` infers `x` as `int`)
- `UnifyWithContext` replaces ad-hoc `Unify` calls in emit methods
- Ternary, match, if-expression, null-coalesce, safe-navigation, and list comprehension all use the inference engine
- `interface{}` in generated code now only appears when the source actually uses `any`

## v0.1.0 — 2026-03-17

Initial release. Enums, match, try, let, lambdas, f-strings, derive, impl, generics, Result/Option, for-in, guard, defer!, unless/until/repeat, list comprehensions, swap, pipe operator, arena, pin/unpin, unsafe cast, mmap, packed, vectorize, select!, fan out/in, concurrent, throttle, retry, breaker. LSP server with completion and go-to-definition.
