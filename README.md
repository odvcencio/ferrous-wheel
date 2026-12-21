# Ferrous Wheel

A scripting-friendly, Rust-inspired superset of Go with zero-ceremony scripts, argv-safe command templates, declarative CLI flags, sum types, pattern matching, structured concurrency, and low-level memory primitives. Everything compiles to standard Go with no runtime library and no CGO.

Built on [gotreesitter](https://github.com/odvcencio/gotreesitter)'s `grammargen` — a pure-Go grammar generator with a verified embedded grammar artifact (`GLR=0`). Original idea inspired by [dingo](https://github.com/MadAppGang/dingo).

## Agent Skill

Agents working with Ferrous Wheel should use the [using-ferrous-wheel](https://github.com/odvcencio/m31labs-skills/blob/main/skills/using-ferrous-wheel/SKILL.md) skill.

## Quick taste

Write a self-contained executable script with zero boilerplate — no `package main`, no `import` list, no `if err != nil` pyramid:

```fw
#!/usr/bin/env ferrous-wheel

flags! {
    dir: string = ".", short: "d", "repository directory"
    verbose: bool = false, short: "v", "enable debug logs"
}

let branch = $`git -C {dir} rev-parse --abbrev-ref HEAD`?
let files = $`git -C {dir} ls-files`.Lines()?
let by_ext = map{filepath.Ext(f): f for f in files if filepath.Ext(f) != ""}

debug "scanned repo", branch, count: len(files)
info f"on {color.cyan(branch)} with {len(files)} tracked files ({len(by_ext)} extensions)"
```

Or use Ferrous Wheel as a full Go superset for libraries and binaries (`enum`, `derive`, `impl`, `match`, `fn`, generics, concurrency, `mmap`, `arena`).

## Install

Use Go 1.25.0 or newer. The Go module path is `m31labs.dev/ferrous-wheel`.
Pin the Ferrous Wheel release in build scripts. This example uses v0.12.0:

```bash
mkdir -p .bin
GOBIN="$PWD/.bin" GOWORK=off go install m31labs.dev/ferrous-wheel/cmd/ferrous-wheel@v0.12.0
```

The pinned compiler can build or run a script:

```bash
./.bin/ferrous-wheel build myfile.fw -o dist/myapp
./dist/myapp "two words"
./.bin/ferrous-wheel run myfile.fw -- "two words"
```

Invoke the installed binary directly when you need the script's exit code.
The `go run` wrapper returns code 1 for a nonzero program exit.

The v0.6.0 `run` command accepts no program arguments, starts the program in
a staging directory, and reports exit code 1 for any nonzero program exit.
For scripts that used v0.6.0, check any relative paths when you move to
v0.7.0. The new `run` command starts in the caller's working directory unless
you set `--cwd`. It passes arguments after `--` and returns the program's
exit code.

## Usage

```bash
ferrous-wheel --help                                 # top-level help (or `-h` / `help <command>`)
ferrous-wheel myfile.fw --arg value                # direct script shorthand (shebang-ready)
ferrous-wheel run   myfile.fw arg1 --flag          # transpile + cached compile + execute (`--` optional)
ferrous-wheel run   --watch myfile.fw              # re-run automatically on .fw changes
ferrous-wheel run   --cwd ./work myfile.fw -- "two words"
ferrous-wheel run   - -- arg1 < script.fw          # run a script from stdin
ferrous-wheel -e    'fmt.Println(2 + 40)'          # inline one-liner (or `eval`)
ferrous-wheel eval  --cwd ./work 'fmt.Println($`pwd`?)'
ferrous-wheel test  -v ./pkg                       # run .fw + *_test.fw (flags before or after target, or after `--`)
ferrous-wheel emit  myfile.fw                      # transpile to Go on stdout (`--go` explicit, `-` for stdin)
ferrous-wheel emit  --go myfile.fw                 # emit standalone Go (zero-dep when using stdlib + $`...`)
ferrous-wheel emit  --gsx myfile.fw                # emit native .gsx components and islands
ferrous-wheel verify [--strict] myfile.fw          # run formal theorems, contracts, and lock analysis
ferrous-wheel build myfile.fw -o dist/myapp        # compile a native binary
ferrous-wheel package --compiler-sha256 HEX --go-version go1.25.1 --go-sha256 HEX --target linux/amd64 --out dist/pkg myfile.fw
ferrous-wheel cache dir                            # show compiled script cache directory
ferrous-wheel cache clean                          # clear compiled script cache
ferrous-wheel fmt   myfile.fw                      # format .fw source (stdout)
ferrous-wheel fmt   -w myfile.fw                   # format in-place
ferrous-wheel fmt   --check myfile.fw              # check formatting (CI)
ferrous-wheel lint  myfile.fw ./scripts            # report what run would reject or warn about
ferrous-wheel version                              # print the release this binary was built from
ferrous-wheel lsp                                  # start language server
```

`run` (and direct `ferrous-wheel <script.fw> [args]`) starts in the caller's working directory unless `--cwd` is set, forwards trailing arguments directly (`--` is optional after `<file.fw|dir>`), propagates signals to the child process group, and returns the script's exact exit code. All build/test staging stays out-of-tree under `$TMPDIR`, leaving zero `.ferrous-wheel-build` or `.ferrous-wheel-test-*` directories inside the repository. Add `--watch` (`-w`) to automatically re-run on `.fw` edits. Single-file and inline runs cache compiled binaries by content, `go.mod`/`go.sum`, local module imports, and Go toolchain hash (override with `FW_CACHE_DIR` or disable with `FW_NO_CACHE=1`), so unchanged scripts start in milliseconds.

`test` transpiles `.fw` and `*_test.fw` files into an out-of-tree Go overlay (mapping `foo_test.fw` to `foo_fw_test.go`) and runs `go test` with Go test flags passed before the target, after the target, or after `--` (`ferrous-wheel test -v ./scripts`). `emit` writes standard Go source to stdout with a generated-file header (accepts `-` for stdin). `build` accepts `-o` for the output path. `fmt` formats `.fw` source files (tabs, operator spacing, match arm alignment, `flags!` fields). `lint` runs 19 built-in rules and reports diagnostics; errors block transpilation while warnings do not.

`package` checks the SHA-256 values of the running compiler and Go executable.
It also checks the exact Go version. Pass `--go PATH` to select the Go
executable. Pass `--target OS/ARCH` more than once to build several targets.
The command writes binaries and `manifest.json` to a new output directory.
The manifest records source, module, tool, and artifact checksums. Linux
targets use CGO-disabled static binaries. Keep the compiler and Go toolchain
pins with the manifest when you publish an artifact.

### Directory packages

Directory mode builds all `.fw` files in one directory as one
Go package. Give `run`, `build`, or `package` a directory to use it. A
`file.fw` argument still builds only that file. This keeps existing scripts
that share a directory independent.

Directory mode includes every `.fw` file in each package. It does not apply
Go build tags to `.fw` files.

```bash
ferrous-wheel run ./cmd/tool -- "two words"
ferrous-wheel build ./cmd/tool -o dist/tool
```

The compiler follows imports within the nearest Go module and builds local
`.fw` packages with their Go packages. Directory builds ignore a caller's
`go.work` file. The compiler uses the source directory for Go
imports and `go:embed` paths. It reports an import cycle with a source file
and line. Without a `go.mod`, it builds the input directory in a temporary
module and includes adjacent assets. `run` still starts the program in the
caller's working directory. Set `--cwd ./cmd/tool` when the program reads an
adjacent file at run time.

A `file.fw` script in a Go module can import the local `.fw` packages of that
module too. `run` and `build` transpile the imported packages and leave the
other scripts in the folder out of the build. Such a script is built on
every run: the binary cache is for scripts that import no local `.fw`
package. `package` refuses it and asks for the directory, because the
single-file manifest names one source file.

Directory `package` output uses manifest schema 2. Its `sourceFiles` list has
each reachable `.fw` file in sorted module-relative order. `packageSHA256`
hashes each path and file hash in that order. The existing `file.fw` package
form keeps manifest schema 1.

### Static build policy

The `--policy FILE` option checks agent-run source with `run`,
`build`, or `package` before compilation or execution. The policy file uses
JSON. For example:

```json
{
  "allowedImports": ["fmt", "os", "m31labs.dev/ferrous-wheel/hostfs"],
  "denyProcess": true,
  "denyNetwork": true,
  "fileRoots": ["/srv/agent-work"]
}
```

```bash
ferrous-wheel run --policy agent-policy.json ./cmd/tool
ferrous-wheel build --policy agent-policy.json ./cmd/tool -o dist/tool
```

`package` also accepts `--policy FILE` before its input. It writes the policy
file's SHA-256 hash as `policySHA256` in the manifest. For a directory input,
the policy checks each reachable `.fw` file. For a file input, it checks only
that file. Policy checks cover explicit imports, script-mode auto-imports,
``$`...` `` command templates (`denyProcess` and implicit `os/exec`), and
`mmap file` blocks (`fileRoots` and implicit `os`/`syscall`). A denied call
reports its file, line, and column. The policy path is relative to the caller's
working directory. `--cwd` changes only the
program's working directory.

This policy is a build gate, not a sandbox. It checks direct source calls.
It does not inspect Go files, imported package code, reflection, symlinks, or
child process effects. A file-root rule rejects dynamic paths. File roots
use the build host's path rules; `package` rejects them when the target OS
differs from the build host. See [policy/README.md](policy/README.md) for rule
details.

### Version policy

Pin a released compiler version and the Go toolchain in automation. Ferrous
Wheel follows semantic versioning for `.fw` syntax and CLI behavior. A major
version can change existing source behavior. A minor version can add syntax
or commands. A patch version fixes defects without changing documented
behavior. The package manifest has its own schema version.

Generated Go is a build artifact. Its text and private helper names can
change between compiler releases. Build it with the compiler and Go version
that the package manifest records. Keep `.fw` files as the source of record.

---

## Scripting

### Script mode & shebangs

Omit `package main` and `func main()` to write a script directly at top level. Ferrous Wheel wraps top-level statements into `_fwScript() error` called from `main()`, prints any returned error to stderr, and exits `1`:

```fw
#!/usr/bin/env ferrous-wheel

let raw = os.ReadFile("go.mod")?
let lines = strings.Split(strings.TrimSpace(string(raw)), "\n")
fmt.Println(f"go.mod has {len(lines)} lines")
```

- **Auto-imports in script mode**: Unqualified references to common Go stdlib packages (`bufio`, `bytes`, `context`, `errors`, `exec`, `filepath`, `flag`, `fmt`, `http`, `io`, `json`, `maps`, `math`, `os`, `regexp`, `slices`, `sort`, `strconv`, `strings`, `sync`, `time`, `url`) as well as `ops`, `hostfs`, and `web` are imported automatically — including inside `f"..."` and ``$`...` `` interpolations — unless shadowed by a local declaration.
- **Top-level `?` and `defer!`**: Work directly at script scope, and `fn main() -> error` / `func main() error` wrap cleanly into standard Go `main()`.

### Argv-safe command templates (``$`...` `` / `$"..."`)

Run external programs concisely **without `/bin/sh`**. Templates are tokenized into discrete `argv` elements at compile time, so interpolated `{var}` values can never cause shell injection:

```fw
let dir = "./my repo"
let sha = $`git -C {dir} rev-parse --short HEAD`?           // shorthand for .Text()?
$`go test ./...`?                                           // statement shorthand for .Run()? (streams stdout/stderr)

let extra = ["--stat", "--oneline"]
let log_lines = $`git log -n 5 {extra...}`.Cwd(dir).Lines()? // {slice...} or {...slice} spreads []string args

let clean = $`git diff --quiet`.Ok()                         // true iff exit status 0
let tag = $`git describe --tags --abbrev=0` or "v0.0.0"      // inline fallback on error

var info struct { Name string `json:"name"` }
$`gh repo view --json name`.JSON(&info)?                     // JSON stdout -> struct (alias for .Decode(&info)?)
let rawObj = $`gh repo view --json name`.JSON()?             // 0-arg form returns map[string]any
```

Available chainable methods: `.Cwd(dir)` / `.Dir(dir)`, `.Env(k, v)`, `.Stdin(r)`, `.StdinString(s)`, `.Timeout(d)` (supports duration literals like `5s`, `250ms`), and `.Pipe(next)`.
Multi-stage pipelines connect natively with `|` (wired directly via `os.Pipe()`, no `/bin/sh`, portable `pipefail` semantics):

```fw
let top = ($`git log --format=%an` | $`sort` | $`uniq -c` | $`sort -rn` | $`head -5`)?
```

Available execution methods: `.Text()`, `.Raw()`, `.Bytes()`, `.Lines()`, `.Combined()`, `.Output()`, `.Decode(&dst)`, `.JSON()` / `.JSON(&dst)`, `.Dig(path...)`, `.DigString(path...)`, `.DigInt(path...)`, `.Run()`, `.Stream()`, `.Tee()`, `.Quiet()`, `.Ok()`.
Inside ``$`...` ``, double quotes group spaces while still interpolating `{expr}`, and single quotes preserve literal text.

### Duration, Byte-Size, and Hoisted Regex Literals

- **Durations** (`ns`, `us`, `µs`, `ms`, `s`, `m`, `h`, `d`, including decimals like `1.5s`): compile directly to `time.Duration` and auto-import `time`.
- **Byte sizes** (`B`, `KB`, `KiB`, `MB`, `MiB`, `GB`, `GiB`, `TB`, `TiB`): compile to exact untyped integer byte counts (`16MB` -> `16777216`), working with `arena scratch 16MB`, `make([]byte, 64KB)`, and integer parameters.
- **Regex literals** (``r`...` ``): validated at transpile time, deduplicated, and hoisted once to package-level `regexp.MustCompile(...)` variables (auto-importing `regexp`).

### Compiler-owned `memo` and `cached` functions

Synthesize thread-safe (`sync.RWMutex`) typed caches for pure or expensive functions and `impl` / `locked impl` methods — with optional `ttl:`, `max:`, and `singleflight` request coalescing (never holding cache locks across recursive calls and never caching errors or `Err(...)` results):

```fw
memo fn fib(n: int) -> int => n < 2 ? n : fib(n - 1) + fib(n - 2)

cached(ttl: 30s, max: 256, singleflight) locked impl Store {
    fn lookup(self, key: string) -> (Item, error) {
        loadFromDisk(key)
    }
}
```

### Declarative CLI flags (`flags!`)

Declare typed CLI flags without pointer boilerplate. Both snake_case and camelCase variable names automatically expose kebab-case CLI flags (`dry_run` → `--dry-run`, `skipLocalGate` → `--skip-local-gate`), while keeping the original name as a compatible alias (`--skipLocalGate`), and `short:` adds a shorthand alias sharing the same variable:

```fw
flags! {
    dry_run: bool = false, short: "n", "preview actions without applying"
    port: int = 8080, short: "p", "listen port"
    host: string = "127.0.0.1", "bind address"
    tags: []string, short: "t", "repeatable tag flag"
    timeout: time.Duration = 10 * time.Second, "request timeout"
    verbose: bool = false, short: "v", "enable debug logging"
}

debug "parsed flags", host, port, dry_run
let positional = flag.Args()
```

Supported types: `bool`, `string`, `int`, `int64`, `uint`, `uint64`, `float64`, `time.Duration`, and repeatable `[]string`. When the script uses the logging DSL, `verbose: bool` and `quiet: bool` automatically switch the logger level to `debug` / `warn`.

### Idiomatic ops script dialect & CI portability

For single-file release, deploy, and ops automation, prefer **top-level script mode** (omitting `package main` and `func main()`):

```fw
#!/usr/bin/env ferrous-wheel

flags! {
    dryRun: bool = false, short: "n", "preview actions without executing"
    skipLocalGate: bool = false, "skip local test gate"
}

guard len(flag.Args()) > 0 else { return fmt.Errorf("expected target environment") }
let target = flag.Args()[0]
let sha = $`git rev-parse --short HEAD`.Text()?

let dispatchArgs = ["workflow", "run", "release.yml"]
if dryRun {
    info f"would run {dispatchArgs} for {target} at {sha}"
    return nil
}

$`gh {dispatchArgs...}`.Stream()?
var runs []struct{ DatabaseID int `json:"databaseId"` }
$`gh run list --json databaseId`.JSON(&runs)?
```

- Top-level `?` and `guard ... else { return fmt.Errorf(...) }` automatically wrap the script in `_fwScript() error`, printing errors to `stderr` and exiting `1`.
- `match` is contextual: `match := re.FindString(s)`, `let match = ...`, `fn f(match: string)`, and `r.match` stay valid alongside `match expr { ... }`.
- Graduate to explicit `package main` when writing multi-file packages, libraries, or custom `init()` / package-level initialization.
- **CI portability (without pre-installing `ferrous-wheel` everywhere):**
  - Emit zero-dependency standalone Go with `ferrous-wheel emit --go script.fw > script.go` (runnable via plain `go run script.go` on any Go runner when using stdlib + `flags!` + ``$`...` ``).
  - Or install a pinned binary in CI using `FW_VERSION=v0.12.0 sh scripts/install.sh` (verifies `SHA256SUMS`, supports `--from-source`) or the composite GitHub Action (`uses: odvcencio/ferrous-wheel@v0.12.0`).

### Concise `fn` declarations, defaults, and named arguments

```fw
fn connect(host: string, port: int = 8080, tls: bool = true) -> string =>
    f"{tls ? "https" : "http"}://{host}:{port}"

fn main {
    let url = connect("api.example.com", tls: false)
    let custom = connect(port: 9000, host: "localhost")
    fmt.Println(url, custom)
}
```

Single-expression `=>` bodies infer their return type automatically, and typed `fn` blocks ending in a value expression return it implicitly (with `None()` and `Err(e)` inferring their enclosing `Option[T]`/`Result[T]` type argument). Inside `impl` blocks, methods support `self`, `mut self` (pointer receiver), and `Self` as the receiver type alias. Calling lambdas with inferred contextual signatures (such as `http.HandlerFunc(fn(w, r) { ... })` or `app.Get("/health", fn(c) => ...)`) infer parameter and return types automatically, and lambdas returning `error` or `Result[T]` support `?`.

### Single-file HTTP servers (`web`)

The zero-dependency auto-imported `web` micro-package (`m31labs.dev/ferrous-wheel/web`) wraps Go's `net/http` `ServeMux` with typed context helpers, route groups, built-in middleware (`WithCORS`/`CORS`, `BearerAuth`, `Timeout`, `Static`/`StaticFS`), SSE streaming (`c.SSE`), redirects (`c.Redirect`), JSON binding (`web.Bind[T]`), automatic `HTTPError` JSON responses, panic recovery, `log/slog` request logging, and graceful `SIGINT`/`SIGTERM` shutdown. Standalone `.fw` scripts work completely offline outside any Go module (see [examples/webserver.fw](examples/webserver.fw)):

```fw
struct CreateTask { Title: string `json:"title"` }

let app = web.New(web.WithCORS())
app.Get("/health", fn(c) => c.JSON(map{"ok": true}))
app.Get("/tasks/{id}", fn(c) {
    let id = c.ParamInt("id")?
    guard let Some(t) = store.get(id) else return c.NotFound(f"task {id} not found")
    c.JSON(t)
})
app.Post("/tasks", fn(c) {
    let req = web.Bind[CreateTask](c)?
    c.Created(store.add(req.Title))
})
app.Listen(":8080")?
```

---

## Type system

### Enums (sum types)

```fw
enum Shape {
    Circle(float64),
    Rect(float64, float64),
    Triangle(float64, float64, float64)
}

func main() {
    let c = Circle(5.0)
    let r = Rect(3.0, 4.0)
    fmt.Println(c, r)
}
```

### Derive — auto-generate implementations

```fw
enum Direction { North, South, East, West }

derive Stringer for Direction   // generates String() string
derive JSON for Direction       // generates MarshalJSON / UnmarshalJSON
derive Equal for Direction      // generates Equal(other Direction) bool
```

### First-class `struct` declarations and `locked fn` / `locked impl`

Declare structs with colon-typed fields and optional struct tags, and let the compiler manage `sync.RWMutex` / `sync.Mutex` locking with compile-time self-deadlock checks:

```fw
struct TaskStore {
    next:  int
    tasks: []Task
}

locked impl TaskStore {
    fn list(self) -> []Task => append([]Task(nil), self.tasks...) // emits RLock / defer RUnlock

    fn add(mut self, title: string) -> Task {                      // emits Lock / defer Unlock
        self.next += 1
        let t = Task{ID: self.next, Title: title}
        self.tasks = append(self.tasks, t)
        return t
    }
}
```

- When a struct has no explicit `sync.Mutex` / `sync.RWMutex` field, `locked impl` or `locked fn` synthesizes `_fwMu sync.RWMutex` automatically and forces pointer receivers so mutexes are never copied by value.
- `self` acquires `RLock`/`RUnlock` (on `sync.RWMutex`) while `mut self` acquires `Lock`/`Unlock`. Standalone top-level `locked fn` uses a synthesized package-level `sync.Mutex`.
- Direct calls from a locked method to another locked method on `self` (or direct recursion inside a standalone `locked fn`) are rejected at compile time so non-reentrant Go mutexes cannot self-deadlock.

### Impl blocks — group methods with their type

```fw
impl Vector {
    fn length(self) float64 {
        return math.Sqrt(self.x*self.x + self.y*self.y)
    }

    fn normalize(self) Vector {
        let l = self.length()
        return Vector{x: self.x / l, y: self.y / l}
    }

    fn dot(self, other Vector) float64 {
        return self.x*other.x + self.y*other.y
    }
}
```

### Generic enums, derives, and impl blocks

```fw
enum Option[T any] {
    Some(T),
    None,
}

type Box[T any] struct {
    value T
}

derive Equal for Box[T]
derive JSON for Box[T]

impl Box[T] {
    fn unwrap(self) T {
        return self.value
    }
}
```

FW-native constructs now preserve generic parameters end to end, so enum constructors, derived methods, and `impl` receivers emit valid generic Go.

### Result and Option types

```fw
func findUser(id int) Result[User] {
    if id <= 0 {
        return Err[User](errors.New("invalid id"))
    }
    return Ok(User{ID: id, Name: "Alice"})   // T inferred from the value
}

func findNickname(id int) Option[string] {
    if id <= 0 {
        return None()                       // T inferred from Option[string] return type
    }
    return Some("alice")                     // T inferred from the value
}

func main() {
    let result = findUser(1)
    let user = result.UnwrapOr(User{Name: "default"})
    let nick = findNickname(1).OkOr(errors.New("no nick"))
    let lazy = nick.UnwrapOrElse(func(err error) string { return err.Error() })
    let mapped = result.Map(func(u User) User { u.Name = strings.ToUpper(u.Name); return u })
    _, _, _, _ = user, nick, lazy, mapped
}
```

Built-in `Result` (`Ok`, `Err`, `UnwrapOr`, `UnwrapOrElse`, `Map`, `AndThen`) and `Option` (`Some`, `None`, `UnwrapOr`, `UnwrapOrElse`, `Map`, `Filter`, `OkOr`) helpers are injected only when referenced. Ferrous Wheel also avoids colliding with user-defined `Result`, `Option`, `Ok`, `Err`, `Some`, or `None` declarations.

---

## Pattern matching

### Match expressions

```fw
fn describe(shape Shape) string => match shape {
    Circle(r) if r > 10.0 => f"big circle ({r:.1f})"
    Circle(r) => f"circle ({r:.1f})"
    Rect(w, h) => f"rect {w}x{h}"
    _ => "other"
}

fn kind(ext: string) -> string => match ext {
    ".go" | ".fw" => "code"
    ".md" | ".txt" => "docs"
    _ => "other"
}
```

`match` supports newline-separated or comma-separated arms, `|` multi-pattern arms, `_` catch-alls, variable binders with guards (`n if n > 0`), enum variant payload destructuring, `Result[T]` (`Ok(v)`/`Err(e)`) and `Option[T]` (`Some(v)`/`None`) patterns, hoisted regex patterns with named capture bindings (`r`^(?P<level>\w+):\s+(?P<msg>.+)$` if level != "DEBUG" => ...`), multi-statement block arms, and void statement-position matches.

### If-let — conditional binding and variant destructuring

```fw
if let u = user {
    fmt.Println(f"Hello, {u.Name}")
} else {
    fmt.Println("No user")
}

if let Some(nick) = findNickname(id) {
    fmt.Println(nick)
}
if let Ok(cfg) = loadConfig(path) {
    fmt.Println(cfg)
}
if let Blue(n) = color {
    fmt.Println(n)
}
```

`guard let` extends `guard ... else ...` to unwrap `Option[T]`, `Result[T]`, enum variants, map comma-ok lookups (`m[k]`), or nilable pointers directly into the enclosing scope — with an optional `where <cond>` predicate clause (for both unwrapped variants and plain bindings):

```fw
guard let Some(task) = store.get(id) else return c.NotFound("missing")
guard let title = strings.TrimSpace(req.Title) where title != "" else return c.BadRequest("title is required")
guard let val = scores["alpha"] else return c.BadRequest("missing score")
guard let mut cfg = loadConfig() else return errors.New("no config")
```

---

## Expressions and bindings

### Let bindings and destructuring — immutable by default

```fw
let x = 42                                      // immutable — reassignment is a compile error
let mut counter = 0                             // mutable — reassignment allowed
let name: string = "Alice"                      // optional type annotation
let (host, port) = parseAddr("localhost:8080")
let { Host: h, Port } = cfg                     // struct destructuring (with optional alias)
let [head, ...rest] = [1, 2, 3, 4]              // slice destructuring with rest
```

Go-native `:=` and `var` remain unrestricted. Immutability is a compile-time check — both `let` and `let mut` emit `:=` in Go.

### Lambdas

```fw
let answer = fn() 42
let double = fn(x) => x * 2
let add = fn(x, y) { return x + y }
let greet = fn(name) f"Hello, {name}!"

let sorted = sort(items, fn(a, b) a.Score > b.Score)
```

### F-strings — rich string interpolation

```fw
let name = "world"
let ratio = 0.75
fmt.Println(f"Hello, {name}! Progress: {ratio * 100:.1f}%")   // %% auto-escaped, format specs
fmt.Println(f"{name=} {ratio=:.2f}")                          // debug shorthand -> name=world ratio=0.75
fmt.Println(f"JSON: {{\"ok\": true}}")                        // {{ / }} literal braces

let report = f`
Host: {cfg.Host}
User: "{user.Name}"
`                                                             // raw multiline f-string
```

### Null coalescing — works on ALL types

```fw
let name = username ?? "anonymous"     // string: empty → default
let count = getCount() ?? 0            // int: zero → default
let user = findUser(id) ?? fallback    // pointer: nil → default
```

### Safe navigation and safe method calls

```fw
let city = user?.Address?.City
let upper = user?.Name?.ToUpper()
let name = getManager()?.Name ?? "unassigned"
```

### Ternary

```fw
let label = count > 0 ? "items" : "empty"
let status = connected ? (healthy ? "ok" : "degraded") : "offline"
```

### If-expressions

```fw
let x = if cond { a } else { b }
let y = if n > 0 { "positive" } else if n == 0 { "zero" } else { "negative" }
```

`if`/`else` in expression position (let RHS, return, call args) compiles to an IIFE. `else` is required. `try`/`?` inside branches is disallowed (would return from the IIFE, not the enclosing function).

### Error propagation (`try`, `?`, and inline `or`)

```fw
fn readData(path: string) -> ([]byte, error) {
    let file = try os.Open(path)         // prefix try
    defer! file.Close()
    let data = io.ReadAll(file)?         // postfix ? (also works inline & on error-only calls)
    return data, nil
}

// Inline error / map-lookup fallback:
let text = readFile("config.json") or "{}"
let port = cfg["port"] or 8080
let data = fetch(url) or err => {
    warn "fetch failed", err
    return fallbackData
}
```

Both `try` and `?` strip the error from `(T, error)` (or check single-`error` calls, or unwrap `Result[T]` values into either `error`-returning or `Result[U]`-returning functions) and propagate on failure. `?` works inline in statements, in `fn main() -> error`, and at top level in script mode.

### Collection literals, comprehensions, ranges, and `in` / `!in`

```fw
let nums = [1, 2, 3, 4]                                   // typed []int literal
let ages = map{"alice": 30, "bob": 25}                    // typed map[string]int literal

let squares = [x * x for x in 1..=5]                      // inclusive range ..=
let labeled = [f"{i}:{w}" for i, w in words if len(w) > 2]
let by_len = map{w: len(w) for w in words if len(w) > 2}  // typed map comprehension
let inverted = map{v: k for k, v in ages}

if 3 in 1..=5 && "alice" in ages && "rust" !in ages {
    fmt.Println("all matched")
}
```

### Pipe operator

```fw
let result = rawData
    |> strings.TrimSpace
    |> strings.Split(_, "\n")                             // _ placeholder for multi-arg calls
    |> fn(lines) => [strings.ToLower(l) for l in lines]
```

---

## Control flow

### For-in loops

```fw
for i in 0..100 {
    fmt.Println(i)
}

for line in lines {
    process(line)
}

for i, item in inventory {
    fmt.Println(f"{i}: {item.Name}")
}
```

### Guard clauses — flatten the pyramid

```fw
func processRequest(req Request) error {
    guard req.Valid() else return errors.New("invalid request")
    guard req.Authenticated() else return errors.New("unauthorized")
    guard len(req.Body) > 0 else return errors.New("empty body")

    // happy path — no nesting
    return handle(req)
}
```

### Unless and until

```fw
unless debug {
    disableVerboseLogging()
}

until server.Ready() {
    time.Sleep(100 * time.Millisecond)
}
```

### Repeat

```fw
repeat 10 {
    sendHeartbeat()
    time.Sleep(time.Second)
}
```

### Swap

```fw
swap(a, b)
swap(matrix[i][j], matrix[j][i])
```

### Defer with error capture

```fw
func writeFile(path string, data []byte) (err error) {
    let f = try os.Create(path)
    defer! f.Close()    // if Close() fails, err captures it

    written, writeErr := f.Write(data)
    _ = written
    guard writeErr == nil else return writeErr
    return nil
}
```

---

## Low-level memory

### Arena allocation — manual bump allocator helpers

```fw
arena scratch {
    // Emits `_arenaAlloc_scratch(size)` backed by a reusable byte slab.
    // Ordinary Go allocations still behave normally unless you call the helper.
    let ptr = _arenaAlloc_scratch(4096)
    let buf = unsafe cast(ptr, *[4096]byte)
    processInPlace(buf[:])
}

arena bigPool 16 * 1024 * 1024 {
    let nodePtr = _arenaAlloc_bigPool(int(unsafe.Sizeof(Node{})))
    let node = unsafe cast(nodePtr, *Node)
    node.Value = 42
}
```

Arena helpers are intentionally explicit: negative sizes panic, zero-size allocations return `nil`, and over-capacity allocations fail fast with a clear panic instead of falling through to a raw slice panic.

### Pin / Unpin — experimental liveness hints

```fw
let data = loadLargeDataset()
pin data       // emit a runtime liveness barrier for the surrounding function

// ... hot path using data ...

unpin data     // emit an immediate KeepAlive barrier at this point
```

### Unsafe cast — raw reinterpretation of fixed-size values and byte slices

```fw
// Reinterpret a float64 as its IEEE-754 bits
let bits = unsafe cast(value, uint64)

// Copy raw bytes into a struct-shaped value
let header = unsafe cast(headerBytes, PacketHeader)
```

When the source is `[]byte`, `unsafe cast` copies the leading bytes into the destination value. For non-slice values of equal size, it reinterprets the in-memory representation directly.

### Memory-mapped I/O

```fw
mmap file "database.bin" as data []byte {
    // data is memory-mapped — reads go straight to the page cache.
    // No heap allocation for the file contents.
    let header = data[0:64]
    let records = data[64:]
    processRecords(records)
}
// File automatically unmapped and closed here.
```

`mmap` currently requires the target binding type to be `[]byte`. Open, stat, map, and unmap failures panic immediately, and empty files produce an empty slice without attempting to map zero bytes.

### Packed annotations and vectorize hints

```fw
packed struct NetworkPacket {
    Version  uint8
    Type     uint8
    Length   uint16
    Checksum uint32
    Payload  [1024]byte
}

vectorize for i in 0..len(data) {
    result[i] = data[i] * scale + offset
}
```

`packed` currently emits a layout warning comment rather than changing Go's field alignment rules.

---

## Concurrency

### Select with sugar

```fw
select! {
    msg from inbox => handleMessage(msg),
    err from errors => log.Fatal(f"error: {err}"),
    tick from heartbeat => sendPing(),
    timeout 30 => log.Warn("idle timeout"),
    default => runtime.Gosched(),
}
```

### Fan out — parallel worker pool

```fw
fan out workers, runtime.NumCPU() {
    for job in jobs {
        let result = process(job)
        results <- result
    }
}
// All workers complete before this line.
```

### Fan in — merge channels

```fw
let merged = fan in [userEvents, systemEvents, adminEvents]

for event in merged {
    dispatch(event)
}
```

### Bounded `parallel` comprehensions and `concurrent(...)` fan-out

Run parallel map/filter comprehensions with deterministic order and optional worker caps (`parallel(N) [...]?`), or fan out heterogeneous branches into typed tuples (`concurrent(a()?, b()?)?`):

```fw
let pages = parallel(8) [fetchPage(ctx, u)? for u in urls if u != ""]?
let (users, orders, stats) = concurrent(fetchUsers(ctx)?, fetchOrders(ctx)?, fetchStats(ctx)?)?
```

For statement-oriented parallel assignments, use `concurrent { ... }`:

```fw
var users []User
var orders []Order
var inventory []Inventory

concurrent {
    users = fetchUsers()
    orders = fetchOrders()
    inventory = fetchInventory()
}
// All three assignments complete here.
let report = buildReport(users, orders, inventory)
```

### Pipeline operator with channels

```fw
let processed = rawStream
    |> decode
    |> validate
    |> enrich
    |> store
```

### Throttle — rate limiting

```fw
for req in requests {
    throttle 1000 {
        handle(req)
    }
}
```

### Retry with exponential backoff

`retry N [delay MS] [backoff FACTOR] [context ctx] { ... }` makes at most
`N` attempts. The delay starts at 100 ms, and the backoff factor defaults to 2.
Return an error from the block to try again.

- If all attempts fail, `retry` wraps the last error. It returns that error
  from a function with an error result, or panics in a function without one.
  It does not sleep after the last attempt.
- `context ctx` stops retry before an attempt or during backoff. Pass `ctx` to
  blocking calls in the block if they must stop during an attempt.

```fw
retry 5 {
    let (resp, err) = http.Get("https://flaky-api.com/data")
    guard err == nil else return err
    guard resp.StatusCode == 200 else return errors.New(f"status {resp.StatusCode}")
}
```

### Circuit breaker

```fw
breaker "payment-gateway" {
    mustCharge(amount)   // panic on failure
}
// After 5 failures, the breaker opens for 30s.
// Requests during cooldown skip the body entirely.
```

---

## Logging and color

### Level-based log statements

```fw
info "server started", port: 8080
warn "slow query", duration_ms: 420, query: q
error "request failed", err
fatal "cannot bind port"           // logs then os.Exit(1)
```

Levels (`trace`, `debug`, `info`, `warn`, `error`, `fatal`) transpile to a `log/slog` backend with a pretty-printing console handler. Attributes are `key: value` pairs or bare identifiers (shorthand for `name: name`).

### `with` — scoped logger attributes

```fw
with request_id: reqID, user: userID {
    info "handling request"
    doWork()
    info "request complete"
}
```

Every log call inside the block automatically includes the `with` attributes.

### `time` — duration-tracked blocks

```fw
time "database query" {
    rows := db.Query(sql)
}
// Logs elapsed duration on exit, with a tree-drawing prefix for nested time blocks.
```

### `log.config!` — top-level directive

```fw
log.config!(level: .debug, format: .pretty, time: .wall)
```

Configures the default `log/slog` logger for the file (can be overridden at runtime via `FW_LOG` and `FW_LOG_FORMAT`):
- `level`: `.trace`, `.debug`, `.info` (default), `.warn`, `.error`
- `format`: `.pretty` (default) or `.json`
- `time`: `.relative` (default elapsed seconds), `.wall` (`HH:MM:SS`), or `.none`

### `color.*` — styled output helpers

```fw
fmt.Println(color.bold(color.red("FAILED")))
fmt.Println(color.green("ok"))
```

Available styles: `red`, `green`, `yellow`, `blue`, `magenta`, `cyan`, `gray`, `bold`, `dim`, `italic`, `underline`. Callees are matched as single `color.<style>` tokens, so `color` and style names remain ordinary identifiers (`let color = "blue"` works cleanly). Automatically disables ANSI escapes when stdout is not a TTY or `NO_COLOR`/`FW_NO_COLOR` is set.

---

## Real-world examples

### Concurrent web scraper

```fw
func scrape(urls []string) []Page {
    let pages = make([]Page, len(urls))

    fan out scrapers, 10 {
        for i, url in urls {
            retry 3 {
                let resp = try http.Get(url)
                let body = try io.ReadAll(resp.Body)
                pages[i] = Page{URL: url, Body: body}
            }
        }
    }

    return [p for p in pages if len(p.Body) > 0]
}
```

### Binary parser

```fw
func parseFrame(raw []byte) Frame {
    guard len(raw) >= 8 else return Frame{}

    let header = unsafe cast(raw[0:4], uint32)
    let length = unsafe cast(raw[4:8], uint32)

    match header {
        0x01 => Frame{Type: "data", Payload: raw[8:8+length]},
        0x02 => Frame{Type: "ack"},
        0xFF => Frame{Type: "close"},
    }
}
```

### Resilient service handler

```fw
func handleOrder(ctx context.Context, order Order) (err error) {
    guard order.Valid() else return errors.New("invalid order")

    var user User
    retry 3 {
        user, err = userClient.Get(ctx, order.UserID)
        guard err == nil else return err
    }

    var inventory Reservation
    var payment Payment
    concurrent {
        inventory = inventoryClient.Reserve(order.Items)
        payment = paymentClient.Authorize(order.Total)
    }

    guard inventory.OK else return errors.New(f"stock: {inventory.Error}")
    guard payment.OK else return errors.New(f"payment: {payment.Error}")

    throttle 100 {
        analytics.Track(f"order:{order.ID}", user.ID)
    }

    breaker "audit-log" {
        mustAudit(order.ID)
    }

    return nil
}
```

### High-performance data pipeline

```fw
func processCSV(path string) []Record {
    mmap file path as data []byte {
        let lines = split(data, '\n')
        let records = [parseLine(l) for l in lines if len(l) > 0]

        fan out workers, runtime.NumCPU() {
            vectorize for i in 0..len(records) {
                records[i].Score = computeScore(records[i])
            }
        }

        return records
    }
}
```

---

## Validation, Proofs, & Embedded Polyglot DSLs

See [examples/polyglot_verified.fw](examples/polyglot_verified.fw) for a single-file runnable example covering all Wave 2 features with zero new external Go dependencies:

- **Validation & Proof Layer (`theorem`, `requires`/`ensures`, `where`/`invariant`)**:
  - `theorem name(params) [requires ...] proves <goal> by <tactic>` with pure-Go tactics (`truth_table`, `algebra`, `bounds`, `decide`, `auto`), plus optional Lean 4 (`by lean`) / Z3 SMT-LIB2 (`by z3`) export & external prover execution.
  - Statically proved `theorem`s and `ensures` clauses are proof-erased at compile time; unproved `ensures` and `requires` enforce runtime checks; refined structs (`where` + `invariant`) generate `Validate() error` (auto-invoked by `web.Bind[T]`).
  - Inter-procedural `locked` analysis detects lock-order inversion deadlock cycles at compile time.
  - Run `ferrous-wheel verify [--strict] <file.fw>` to inspect proof status and counterexamples.
- **Embedded SQL & Live Hover Simulator (`schema!`, `sql`...``)**:
  - Declare tables with `schema! { table users { id: int, pk ... } }` and parameterize queries safely via `sql`SELECT ... WHERE id = {id}`` (`_fwSQLQuery` with `.SQL`, `.Args`, `.QuestionSQL()`, `.Query`, `.QueryRow`, `.Exec`).
  - Validates table/column names against `schema!` and Go structs at compile time; LSP hover executes an in-memory relational simulator (`SELECT`/`JOIN`/`WHERE`/`GROUP BY`/`HAVING`/aggregates/`ORDER BY`/`LIMIT`/`INSERT`/`UPDATE`/`DELETE`) and renders a Markdown result table.
- **Embedded GoSX, Selena, & Elio (`component`/`island`/`gsx`...``, `selena`...``, `elio`...``)**:
  - `component` / `island` declarations and `gsx`...`` templates synthesize `*Props` structs, transpile `{...}` FW expressions & list comprehensions, HTML-escape values safely, and export native `.gsx` via `ferrous-wheel emit --gsx`.
  - `selena`...`` shader blocks compute std140 uniform layouts (`Pack()`) and emit WGSL, GLSL, Metal, and GLES shaders.
  - `elio`...`` compute kernels validate bindings/workgroups, analyze WebGL2 Gather eligibility, compute `DispatchGroups`, and emit WGSL, GLSL compute, and Metal kernels.

## Design notes

- All output is standard Go. No runtime library, no hidden dependencies.
- `let` bindings are immutable by default; `let mut` opts into reassignment. Go-native `:=`/`var` remain unrestricted.
- Bidirectional type inference with constraint solving resolves concrete types through FW constructs (ternary, match, if-expressions, lambdas, pipelines, list/map literals & comprehensions, command templates). `interface{}` / `any` only appears when types are genuinely unresolved or explicitly `any`.
- Lambda parameter types are inferred from call-site and pipeline context — `Map(items, fn(x) => x * 2)` and `"hi" |> fn(s) => s + "!"` infer parameter types automatically.
- Generic support covers plain Go generics plus FW-native `enum`, `derive`, and `impl` constructs.
- `??` and `?.` evaluate their receiver once and use typed checks when the type is resolved; reflection fallback is emitted only for unresolved types.
- `match` supports `_` wildcards, variable binders, guards, and enum payload destructuring; unmatched non-exhaustive expression matches panic at runtime.
- Argv-safe command templates (``$`...` ``) tokenize directly into `[]string` argv arrays and never invoke a shell.
- Built-in helpers (`Result`, `Option`, `_fwCmd`, `_fwlogHandler`, etc.) are injected only when actually used.
- 19 built-in lint rules run automatically before transpilation. Errors block, warnings report.
- Embedded verified `grammar.bin` loads instantaneously with zero runtime grammar compilation (`GLR=0`).
- Auto-injected imports: feature helpers plus common stdlib/`ops`/`hostfs` packages in script mode — only when actually referenced.

## How it works

Ferrous Wheel extends Go's grammar using gotreesitter's `grammargen.ExtendGrammar`. The extended grammar adds ~80 rules on top of Go's 116 rules. A tree-sitter parser (pure Go, no CGO) parses `.fw` files into a concrete syntax tree, then a transpiler walks the tree and emits standard Go.

The suite includes parser tests, transpiler tests, end-to-end compile/run checks, fuzzing, and race detection.

The same architecture powers any grammar extension — see [danmuji](https://github.com/odvcencio/danmuji) for a BDD testing DSL built the same way.

## Tooling

### VS Code extension

Install from the [VS Code Marketplace](https://marketplace.visualstudio.com/items?itemName=odvcencio.ferrous-wheel) or build from source:

```bash
cd editor/vscode && npm install && npx vsce package
```

Features: syntax highlighting (including `#!`, `f\`...\``, `$\`...\``, `flags!`, `color.*`, `!in`), LSP integration (formatting, hover, member/command/auto-import completion, go-to-definition, accurate diagnostics), and up-to-date snippets for all FW constructs.

### Playground

Try Ferrous Wheel in the browser at [play.ferrous-wheel.dev](https://odvcencio.github.io/ferrous-wheel/) — write `.fw` code, see the Go output live, and run it.

### Benchmarks

Runtime parity benchmarks prove FW-generated Go performs identically to hand-written Go:

```bash
go test -bench=. -benchmem ./bench/...
```

See [bench/README.md](bench/README.md) for results.

## License

MIT
