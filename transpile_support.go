package ferrouswheel

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
)

var (
	resultHelperNames = []string{"Result", "Ok", "Err"}
	optionHelperNames = []string{"Option", "Some", "None"}
)

type genericSupportUsage struct {
	usesResult bool
	usesOption bool
	declared   map[string]struct{}
}

func (u genericSupportUsage) declaresAny(names ...string) bool {
	for _, name := range names {
		if _, ok := u.declared[name]; ok {
			return true
		}
	}
	return false
}

func fallbackGenericSupportUsage(code string) genericSupportUsage {
	return genericSupportUsage{
		usesResult: strings.Contains(code, "Result[") ||
			strings.Contains(code, "Ok[") ||
			strings.Contains(code, "Err[") ||
			strings.Contains(code, "Ok(") ||
			strings.Contains(code, "Err(") ||
			strings.Contains(code, ".OkOr("),
		usesOption: strings.Contains(code, "Option[") ||
			strings.Contains(code, "Some[") ||
			strings.Contains(code, "None[") ||
			strings.Contains(code, "Some(") ||
			strings.Contains(code, "None(") ||
			strings.Contains(code, ".OkOr("),
		declared: make(map[string]struct{}),
	}
}

func helperFamilyFromName(name string) (result bool, option bool) {
	switch name {
	case "Result", "Ok", "Err":
		return true, false
	case "Option", "Some", "None":
		return false, true
	default:
		return false, false
	}
}

func recordTopLevelDeclNames(decl ast.Decl, declared map[string]struct{}) {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Name != nil {
			declared[d.Name.Name] = struct{}{}
		}
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				if s.Name != nil {
					declared[s.Name.Name] = struct{}{}
				}
			case *ast.ValueSpec:
				for _, name := range s.Names {
					declared[name.Name] = struct{}{}
				}
			}
		}
	}
}

func markGenericSupportUsage(expr ast.Expr, usage *genericSupportUsage) {
	switch e := expr.(type) {
	case *ast.Ident:
		result, option := helperFamilyFromName(e.Name)
		usage.usesResult = usage.usesResult || result
		usage.usesOption = usage.usesOption || option
	case *ast.IndexExpr:
		markGenericSupportUsage(e.X, usage)
	case *ast.IndexListExpr:
		markGenericSupportUsage(e.X, usage)
	}
}

func analyzeGenericSupportUsage(code string) genericSupportUsage {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "generated.go", code, 0)
	if err != nil {
		return fallbackGenericSupportUsage(code)
	}

	usage := genericSupportUsage{
		declared: make(map[string]struct{}),
	}
	for _, decl := range file.Decls {
		recordTopLevelDeclNames(decl, usage.declared)
	}

	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			markGenericSupportUsage(node.Fun, &usage)
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "OkOr" {
				usage.usesResult = true
				usage.usesOption = true
			}
		case *ast.IndexExpr:
			markGenericSupportUsage(node, &usage)
		case *ast.IndexListExpr:
			markGenericSupportUsage(node, &usage)
		}
		return true
	})

	return usage
}

// detectGenericTypes scans transpiled output for Result[T] and Option[T] usage.
func (t *fwTranspiler) detectGenericTypes(code string) {
	usage := analyzeGenericSupportUsage(code)
	if usage.usesResult && !usage.declaresAny(resultHelperNames...) {
		t.needsResultType = true
	}
	if usage.usesOption && !usage.declaresAny(optionHelperNames...) {
		t.needsOptionType = true
	}
}

const resultTypeDef = `
// Result is a Rust-inspired Result type for explicit error handling.
type Result[T any] struct {
	val T
	err error
	ok  bool
}

func Ok[T any](v T) Result[T]    { return Result[T]{val: v, ok: true} }
func Err[T any](e error) Result[T] { return Result[T]{err: e} }
func (r Result[T]) Unwrap() T      { if !r.ok { panic(r.err) }; return r.val }
func (r Result[T]) UnwrapErr() error { return r.err }
func (r Result[T]) UnwrapOr(def T) T {
	if !r.ok {
		return def
	}
	return r.val
}
func (r Result[T]) UnwrapOrElse(f func(error) T) T {
	if r.ok {
		return r.val
	}
	return f(r.err)
}
func (r Result[T]) IsOk() bool  { return r.ok }
func (r Result[T]) IsErr() bool { return !r.ok }
func (r Result[T]) Map(f func(T) T) Result[T] {
	if r.ok {
		return Ok[T](f(r.val))
	}
	return r
}
func (r Result[T]) AndThen(f func(T) Result[T]) Result[T] {
	if r.ok {
		return f(r.val)
	}
	return r
}
`

const optionTypeDef = `
// Option is a Rust-inspired Option type for explicit nil handling.
type Option[T any] struct {
	val  T
	some bool
}

func Some[T any](v T) Option[T] { return Option[T]{val: v, some: true} }
func None[T any]() Option[T]    { return Option[T]{} }
func (o Option[T]) Unwrap() T   { if !o.some { panic("unwrap on None") }; return o.val }
func (o Option[T]) UnwrapOr(def T) T {
	if !o.some {
		return def
	}
	return o.val
}
func (o Option[T]) IsSome() bool { return o.some }
func (o Option[T]) IsNone() bool { return !o.some }
func (o Option[T]) Map(f func(T) T) Option[T] {
	if o.some {
		return Some[T](f(o.val))
	}
	return o
}
func (o Option[T]) Filter(f func(T) bool) Option[T] {
	if o.some && f(o.val) {
		return o
	}
	return None[T]()
}
func (o Option[T]) UnwrapOrElse(f func() T) T {
	if o.some {
		return o.val
	}
	return f()
}
`

const optionResultBridgeDef = `
func (o Option[T]) OkOr(err error) Result[T] {
	if o.some {
		return Ok[T](o.val)
	}
	return Err[T](err)
}
`

const breakerHelperDef = `
var _fwBreakerStates sync.Map

type _fwBreakerState struct {
	mu       sync.Mutex
	failures int
	lastFail time.Time
}

func _fwBreakerGetState(name string) *_fwBreakerState {
	state, _ := _fwBreakerStates.LoadOrStore(name, &_fwBreakerState{})
	return state.(*_fwBreakerState)
}

func _fwBreakerDo(name string, threshold int, cooldown time.Duration, fn func()) {
	state := _fwBreakerGetState(name)
	state.mu.Lock()
	open := state.failures >= threshold && time.Since(state.lastFail) < cooldown
	state.mu.Unlock()
	if open {
		return
	}

	success := false
	func() {
		defer func() {
			if recover() != nil {
				return
			}
			success = true
		}()
		fn()
	}()

	state.mu.Lock()
	defer state.mu.Unlock()
	if success {
		state.failures = 0
		return
	}
	state.failures++
	state.lastFail = time.Now()
}
`

const throttleHelperDef = `
var _fwThrottleStates sync.Map

type _fwThrottleState struct {
	mu     sync.Mutex
	last   time.Time
	tokens float64
}

func _fwThrottleWait(name string, rate int, burst int) {
	if rate <= 0 {
		panic("throttle rate must be > 0")
	}
	if burst <= 0 {
		panic("throttle burst must be > 0")
	}

	stateAny, _ := _fwThrottleStates.LoadOrStore(name, &_fwThrottleState{
		last:   time.Now(),
		tokens: 0,
	})
	state := stateAny.(*_fwThrottleState)

	for {
		now := time.Now()

		state.mu.Lock()
		elapsed := now.Sub(state.last).Seconds()
		state.last = now
		if elapsed > 0 {
			state.tokens += elapsed * float64(rate)
			if state.tokens > float64(burst) {
				state.tokens = float64(burst)
			}
		}

		if state.tokens >= 1 {
			state.tokens--
			state.mu.Unlock()
			return
		}

		waitSeconds := (1 - state.tokens) / float64(rate)
		state.mu.Unlock()

		wait := time.Duration(waitSeconds * float64(time.Second))
		if wait <= 0 {
			wait = time.Nanosecond
		}
		time.Sleep(wait)
	}
}
`

const fanInHelperDef = `
func _fwFanIn(chans ...interface{}) <-chan interface{} {
	out := make(chan interface{})
	var wg sync.WaitGroup
	for _, ch := range chans {
		wg.Add(1)
		go func(c interface{}) {
			defer wg.Done()
			v := reflect.ValueOf(c)
			for {
				val, ok := v.Recv()
				if !ok { return }
				out <- val.Interface()
			}
		}(ch)
	}
	go func() {
		wg.Wait()
		close(out)
	}()
	return out
}
`

const fwcolorHelperDef = `

var _fwcolorEnabled = func() bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("FW_NO_COLOR") != "" {
		return false
	}
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}()

func _fwcolor(code string, s string) string {
	if !_fwcolorEnabled {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}
`

const fwlogHelperTemplate = `

const _fwLevelTrace = slog.Level(-8)

var _fwlogStart = time.Now()

var _fwlogLevel = %s
var _fwlogFormat = %q
var _fwlogTimeMode = %q

type _fwlogHandler struct {
	level    slog.Level
	timeMode string
	attrs    []slog.Attr
	groups   []string
	mu       *sync.Mutex
	w        *os.File
}

func _fwlogNewHandler(w *os.File, level slog.Level, timeMode string) *_fwlogHandler {
	return &_fwlogHandler{level: level, timeMode: timeMode, w: w, mu: &sync.Mutex{}}
}

func (h *_fwlogHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level
}

func (h *_fwlogHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	var b strings.Builder

	// Timestamp
	switch h.timeMode {
	case "none":
		// omit timestamp
	case "wall":
		b.WriteString(time.Now().Format("15:04:05"))
		b.WriteString("  ")
	default:
		elapsed := time.Since(_fwlogStart).Seconds()
		fmt.Fprintf(&b, "%%5.1fs  ", elapsed)
	}

	// Colored level label
	label := r.Level.String()
	switch {
	case r.Level < slog.LevelDebug:
		label = "TRACE"
		if _fwcolorEnabled { label = "\033[2m" + label + "\033[0m" }
	case r.Level < slog.LevelInfo:
		label = "DEBUG"
		if _fwcolorEnabled { label = "\033[90m" + label + "\033[0m" }
	case r.Level < slog.LevelWarn:
		label = "INFO "
		if _fwcolorEnabled { label = "\033[32m" + label + "\033[0m" }
	case r.Level < slog.LevelError:
		label = "WARN "
		if _fwcolorEnabled { label = "\033[33m" + label + "\033[0m" }
	default:
		label = "ERROR"
		if _fwcolorEnabled { label = "\033[31m" + label + "\033[0m" }
	}
	b.WriteString(label)
	b.WriteString("  ")

	// Message
	b.WriteString(r.Message)

	// Handler-level attrs
	for _, a := range h.attrs {
		fmt.Fprintf(&b, "  %%s=%%v", a.Key, a.Value)
	}

	// Record attrs
	r.Attrs(func(a slog.Attr) bool {
		fmt.Fprintf(&b, "  %%s=%%v", a.Key, a.Value)
		return true
	})

	b.WriteByte('\n')
	h.w.WriteString(b.String())
	return nil
}

func (h *_fwlogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h2 := *h
	h2.attrs = append(append([]slog.Attr{}, h.attrs...), attrs...)
	return &h2
}

func (h *_fwlogHandler) WithGroup(name string) slog.Handler {
	h2 := *h
	h2.groups = append(append([]string{}, h.groups...), name)
	return &h2
}

var _fwcolorEnabled = func() bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("FW_NO_COLOR") != "" {
		return false
	}
	fi, err := os.Stderr.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}()

func _fwcolor(code string, s string) string {
	if !_fwcolorEnabled {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

func _fwInstallLogger(level slog.Level, format, timeMode string) {
	if format == "json" {
		opts := &slog.HandlerOptions{Level: level}
		if timeMode == "none" {
			opts.ReplaceAttr = func(_ []string, a slog.Attr) slog.Attr {
				if a.Key == slog.TimeKey {
					return slog.Attr{}
				}
				return a
			}
		}
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, opts)))
		return
	}
	handler := _fwlogNewHandler(os.Stderr, level, timeMode)
	slog.SetDefault(slog.New(handler))
}

func _fwSetLogLevel(level slog.Level) {
	format := _fwlogFormat
	if envFmt := os.Getenv("FW_LOG_FORMAT"); envFmt != "" {
		format = strings.ToLower(envFmt)
	}
	_fwInstallLogger(level, format, _fwlogTimeMode)
}

func init() {
	level := _fwlogLevel

	// Environment override
	if envLevel := os.Getenv("FW_LOG"); envLevel != "" {
		switch strings.ToLower(envLevel) {
		case "trace":
			level = _fwLevelTrace
		case "debug":
			level = slog.LevelDebug
		case "info":
			level = slog.LevelInfo
		case "warn":
			level = slog.LevelWarn
		case "error":
			level = slog.LevelError
		}
	}

	format := _fwlogFormat
	if envFmt := os.Getenv("FW_LOG_FORMAT"); envFmt != "" {
		format = strings.ToLower(envFmt)
	}

	_fwInstallLogger(level, format, _fwlogTimeMode)
}
`

const fwlogTimeHelperDef = `

var _fwlogDepth int

func _fwlogTreePrefix() string {
	var b strings.Builder
	for i := 0; i < _fwlogDepth; i++ {
		b.WriteString("│ ")
	}
	return b.String()
}

func _fwlogTreeClose() string {
	var b strings.Builder
	for i := 0; i < _fwlogDepth; i++ {
		if i == _fwlogDepth-1 {
			b.WriteString("└ ")
		} else {
			b.WriteString("│ ")
		}
	}
	return b.String()
}
`

// tryErrHelperDef backs `call()?` as a statement when the type environment
// cannot tell how many results the call has. Go passes all results of a call
// to a variadic parameter, so one helper covers `error`, `(T, error)` and
// longer result lists. A Result value reports its own error. A last result
// that is not an error stops the script with a message that names its type.
const tryErrHelperDef = `
func _fwLastErr(results ...any) error {
	if len(results) == 0 {
		return nil
	}
	last := results[len(results)-1]
	if last == nil {
		return nil
	}
	if err, ok := last.(error); ok {
		return err
	}
	if res, ok := last.(interface {
		IsErr() bool
		UnwrapErr() error
	}); ok {
		if res.IsErr() {
			return res.UnwrapErr()
		}
		return nil
	}
	panic(fmt.Sprintf("ferrous-wheel: ? needs a call whose last result is an error or a Result, got %T", last))
}
`

const containsHelperDef = `
func _fwContains(haystack, needle any) bool {
	if haystack == nil {
		return false
	}
	if s, ok := haystack.(string); ok {
		if sub, ok := needle.(string); ok {
			return strings.Contains(s, sub)
		}
		if r, ok := needle.(rune); ok {
			return strings.ContainsRune(s, r)
		}
	}
	rv := reflect.ValueOf(haystack)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		nv := needle
		for i := 0; i < rv.Len(); i++ {
			if reflect.DeepEqual(rv.Index(i).Interface(), nv) {
				return true
			}
		}
	case reflect.Map:
		kv := reflect.ValueOf(needle)
		if !kv.IsValid() || !kv.Type().AssignableTo(rv.Type().Key()) {
			return false
		}
		return rv.MapIndex(kv).IsValid()
	}
	return false
}
`

const unsafeCastHelperDef = `
func _fwUnsafeCast[To any, From any](from From) To {
	var out To

	if data, ok := any(from).([]byte); ok {
		size := int(unsafe.Sizeof(out))
		if len(data) < size {
			panic("unsafe cast requires enough bytes in source slice")
		}
		copy(unsafe.Slice((*byte)(unsafe.Pointer(&out)), size), data[:size])
		return out
	}

	if unsafe.Sizeof(from) != unsafe.Sizeof(out) {
		panic("unsafe cast size mismatch")
	}
	return *(*To)(unsafe.Pointer(&from))
}
`

const fwCmdHelperDef = `
type _fwCmdResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

type _fwCmd struct {
	argv    []string
	cwd     string
	env     []string
	stdin   io.Reader
	timeout time.Duration
	prev    *_fwCmd
}

func _fwNewCmd(argv ...string) *_fwCmd {
	return &_fwCmd{argv: argv}
}

func (c *_fwCmd) Pipe(next *_fwCmd) *_fwCmd {
	if next == nil {
		return c
	}
	next.prev = c
	return next
}

func (c *_fwCmd) Cwd(dir string) *_fwCmd {
	c.cwd = dir
	return c
}

func (c *_fwCmd) Dir(dir string) *_fwCmd {
	c.cwd = dir
	return c
}

func (c *_fwCmd) Env(key, val string) *_fwCmd {
	if len(c.env) == 0 {
		c.env = append([]string(nil), os.Environ()...)
	}
	c.env = append(c.env, key+"="+val)
	return c
}

func (c *_fwCmd) Stdin(r io.Reader) *_fwCmd {
	c.stdin = r
	return c
}

func (c *_fwCmd) StdinString(s string) *_fwCmd {
	c.stdin = strings.NewReader(s)
	return c
}

func (c *_fwCmd) Timeout(d time.Duration) *_fwCmd {
	c.timeout = d
	return c
}

func (c *_fwCmd) prepare() (*exec.Cmd, context.CancelFunc, error) {
	if len(c.argv) == 0 || c.argv[0] == "" {
		return nil, func() {}, fmt.Errorf("command has no executable")
	}
	ctx := context.Background()
	cancel := func() {}
	if c.timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
	}
	cmd := exec.CommandContext(ctx, c.argv[0], c.argv[1:]...)
	if c.cwd != "" {
		cmd.Dir = c.cwd
	}
	if len(c.env) > 0 {
		cmd.Env = c.env
	}
	if c.stdin != nil {
		cmd.Stdin = c.stdin
	}
	return cmd, cancel, nil
}

func (c *_fwCmd) formatErr(err error, stderr string) error {
	msg := strings.TrimSpace(stderr)
	if msg != "" {
		return fmt.Errorf("%s: %w: %s", c.argv[0], err, msg)
	}
	return fmt.Errorf("%s: %w", c.argv[0], err)
}

func (c *_fwCmd) stages() []*_fwCmd {
	var rev []*_fwCmd
	for cur := c; cur != nil; cur = cur.prev {
		rev = append(rev, cur)
	}
	out := make([]*_fwCmd, len(rev))
	for i := range rev {
		out[i] = rev[len(rev)-1-i]
	}
	return out
}

func (c *_fwCmd) runPipeline(stdout io.Writer, stderrToOS bool) (string, int, error) {
	stages := c.stages()
	if len(stages) == 0 {
		return "", -1, fmt.Errorf("empty command pipeline")
	}
	var timeout time.Duration
	for _, s := range stages {
		if len(s.argv) == 0 || s.argv[0] == "" {
			return "", -1, fmt.Errorf("command has no executable")
		}
		if s.timeout > 0 {
			timeout = s.timeout
		}
	}

	ctx := context.Background()
	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()

	pipes := make([][2]*os.File, len(stages)-1)
	closePipes := func() {
		for i := range pipes {
			if pipes[i][0] != nil {
				_ = pipes[i][0].Close()
				pipes[i][0] = nil
			}
			if pipes[i][1] != nil {
				_ = pipes[i][1].Close()
				pipes[i][1] = nil
			}
		}
	}
	for i := 0; i < len(stages)-1; i++ {
		pr, pw, err := os.Pipe()
		if err != nil {
			closePipes()
			return "", -1, err
		}
		pipes[i] = [2]*os.File{pr, pw}
	}

	cmds := make([]*exec.Cmd, len(stages))
	stderrBufs := make([]bytes.Buffer, len(stages))
	last := len(stages) - 1
	for i, s := range stages {
		cmd := exec.CommandContext(ctx, s.argv[0], s.argv[1:]...)
		if s.cwd != "" {
			cmd.Dir = s.cwd
		}
		if len(s.env) > 0 {
			cmd.Env = s.env
		}
		if i == 0 {
			if s.stdin != nil {
				cmd.Stdin = s.stdin
			} else if stderrToOS {
				cmd.Stdin = os.Stdin
			}
		} else {
			cmd.Stdin = pipes[i-1][0]
		}
		if i < last {
			cmd.Stdout = pipes[i][1]
		} else {
			cmd.Stdout = stdout
		}
		if stderrToOS {
			cmd.Stderr = os.Stderr
		} else {
			cmd.Stderr = &stderrBufs[i]
		}
		cmds[i] = cmd
	}

	started := 0
	for i, cmd := range cmds {
		if err := cmd.Start(); err != nil {
			closePipes()
			cancel()
			for j := 0; j < started; j++ {
				_ = cmds[j].Wait()
			}
			return stderrBufs[i].String(), -1, stages[i].formatErr(err, stderrBufs[i].String())
		}
		started++
		if i < last && pipes[i][1] != nil {
			_ = pipes[i][1].Close()
			pipes[i][1] = nil
		}
		if i > 0 && pipes[i-1][0] != nil {
			_ = pipes[i-1][0].Close()
			pipes[i-1][0] = nil
		}
	}

	errs := make([]error, len(stages))
	exitCodes := make([]int, len(stages))
	for i, cmd := range cmds {
		errs[i] = cmd.Wait()
		if errs[i] != nil {
			exitCodes[i] = -1
			if exitErr, ok := errs[i].(*exec.ExitError); ok {
				exitCodes[i] = exitErr.ExitCode()
			}
		}
	}

	// Portable pipefail: report the first non-zero stage failure, ignoring
	// upstream SIGPIPE when the final stage exited cleanly.
	for i, err := range errs {
		if err == nil {
			continue
		}
		if i < last && errs[last] == nil && (exitCodes[i] == 141 || strings.Contains(err.Error(), "broken pipe")) {
			continue
		}
		return stderrBufs[i].String(), exitCodes[i], stages[i].formatErr(err, stderrBufs[i].String())
	}
	return "", 0, nil
}

func (c *_fwCmd) Output() (_fwCmdResult, error) {
	if c.prev != nil {
		var stdout bytes.Buffer
		stderrStr, code, err := c.runPipeline(&stdout, false)
		return _fwCmdResult{
			Stdout:   stdout.String(),
			Stderr:   stderrStr,
			ExitCode: code,
		}, err
	}
	cmd, cancel, err := c.prepare()
	if err != nil {
		return _fwCmdResult{ExitCode: -1}, err
	}
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	res := _fwCmdResult{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		ExitCode: 0,
	}
	if runErr != nil {
		res.ExitCode = -1
		if exitErr, ok := runErr.(*exec.ExitError); ok {
			res.ExitCode = exitErr.ExitCode()
		}
		return res, c.formatErr(runErr, res.Stderr)
	}
	return res, nil
}

func (c *_fwCmd) Bytes() ([]byte, error) {
	res, err := c.Output()
	if err != nil {
		return nil, err
	}
	return []byte(res.Stdout), nil
}

func (c *_fwCmd) Raw() (string, error) {
	res, err := c.Output()
	if err != nil {
		return "", err
	}
	return res.Stdout, nil
}

func (c *_fwCmd) Text() (string, error) {
	res, err := c.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Stdout), nil
}

func (c *_fwCmd) Lines() ([]string, error) {
	res, err := c.Output()
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimRight(strings.ReplaceAll(res.Stdout, "\r\n", "\n"), "\n")
	if trimmed == "" {
		return nil, nil
	}
	return strings.Split(trimmed, "\n"), nil
}

func (c *_fwCmd) Decode(dst any) error {
	raw, err := c.Bytes()
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func (c *_fwCmd) Run() error {
	if c.prev != nil {
		_, _, err := c.runPipeline(os.Stdout, true)
		return err
	}
	cmd, cancel, err := c.prepare()
	if err != nil {
		return err
	}
	defer cancel()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if c.stdin == nil {
		cmd.Stdin = os.Stdin
	}
	if err := cmd.Run(); err != nil {
		return c.formatErr(err, "")
	}
	return nil
}

func (c *_fwCmd) Quiet() error {
	if c.prev != nil {
		_, _, err := c.runPipeline(io.Discard, false)
		return err
	}
	cmd, cancel, err := c.prepare()
	if err != nil {
		return err
	}
	defer cancel()
	var stderr bytes.Buffer
	cmd.Stdout = io.Discard
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return c.formatErr(err, stderr.String())
	}
	return nil
}

func (c *_fwCmd) Ok() bool {
	return c.Quiet() == nil
}

func (c *_fwCmd) Stream() error {
	return c.Run()
}

func (c *_fwCmd) Tee() (_fwCmdResult, error) {
	if c.prev != nil {
		var stdout bytes.Buffer
		stderrStr, code, err := c.runPipeline(io.MultiWriter(os.Stdout, &stdout), true)
		return _fwCmdResult{
			Stdout:   stdout.String(),
			Stderr:   stderrStr,
			ExitCode: code,
		}, err
	}
	cmd, cancel, err := c.prepare()
	if err != nil {
		return _fwCmdResult{ExitCode: -1}, err
	}
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = io.MultiWriter(os.Stdout, &stdout)
	cmd.Stderr = io.MultiWriter(os.Stderr, &stderr)
	if c.stdin == nil {
		cmd.Stdin = os.Stdin
	}
	runErr := cmd.Run()
	res := _fwCmdResult{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		ExitCode: 0,
	}
	if runErr != nil {
		res.ExitCode = -1
		if exitErr, ok := runErr.(*exec.ExitError); ok {
			res.ExitCode = exitErr.ExitCode()
		}
		return res, c.formatErr(runErr, res.Stderr)
	}
	return res, nil
}

func (c *_fwCmd) Combined() (string, error) {
	if c.prev != nil {
		var stdout bytes.Buffer
		stderrStr, _, err := c.runPipeline(&stdout, false)
		return strings.TrimSpace(stdout.String() + stderrStr), err
	}
	cmd, cancel, err := c.prepare()
	if err != nil {
		return "", err
	}
	defer cancel()
	out, runErr := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if runErr != nil {
		return text, c.formatErr(runErr, text)
	}
	return text, nil
}

func (c *_fwCmd) JSON() (map[string]any, error) {
	var out map[string]any
	if err := c.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func _fwDigValue(cur any, path ...any) (any, error) {
	for _, seg := range path {
		switch node := cur.(type) {
		case map[string]any:
			key, ok := seg.(string)
			if !ok {
				return nil, fmt.Errorf("expected string key for map, got %T", seg)
			}
			next, exists := node[key]
			if !exists {
				return nil, fmt.Errorf("missing key %q", key)
			}
			cur = next
		case []any:
			var idx int
			switch v := seg.(type) {
			case int:
				idx = v
			case int64:
				idx = int(v)
			case uint:
				idx = int(v)
			default:
				return nil, fmt.Errorf("expected int index for slice, got %T", seg)
			}
			if idx < 0 || idx >= len(node) {
				return nil, fmt.Errorf("slice index %d out of range [0:%d)", idx, len(node))
			}
			cur = node[idx]
		default:
			return nil, fmt.Errorf("cannot index %T at %v", cur, seg)
		}
	}
	return cur, nil
}

func (c *_fwCmd) Dig(path ...any) (any, error) {
	raw, err := c.Bytes()
	if err != nil {
		return nil, err
	}
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	return _fwDigValue(root, path...)
}

func (c *_fwCmd) DigString(path ...any) (string, error) {
	v, err := c.Dig(path...)
	if err != nil {
		return "", err
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("expected string at %v, got %T", path, v)
	}
	return s, nil
}

func (c *_fwCmd) DigInt(path ...any) (int, error) {
	v, err := c.Dig(path...)
	if err != nil {
		return 0, err
	}
	switch n := v.(type) {
	case float64:
		if float64(int(n)) != n {
			return 0, fmt.Errorf("expected integer at %v, got %v", path, n)
		}
		return int(n), nil
	case int:
		return n, nil
	case int64:
		return int(n), nil
	case uint:
		return int(n), nil
	default:
		return 0, fmt.Errorf("expected integer at %v, got %T", path, v)
	}
}
`

const fwFlagSliceHelperDef = `
type _fwStringSliceFlag struct {
	dst *[]string
	set bool
}

func (f *_fwStringSliceFlag) String() string {
	if f == nil || f.dst == nil {
		return ""
	}
	return strings.Join(*f.dst, ",")
}

func (f *_fwStringSliceFlag) Set(val string) error {
	if !f.set {
		*f.dst = nil
		f.set = true
	}
	*f.dst = append(*f.dst, val)
	return nil
}
`

// injectGenericTypes appends Result and Option type definitions at the end of
// the file when the transpiled code references them.
func (t *fwTranspiler) injectGenericTypes(code string, opts TranspileOptions) string {
	if (!t.needsResultType || opts.OmitResultType) && (!t.needsOptionType || opts.OmitOptionType) {
		return code
	}
	var b strings.Builder
	b.WriteString(code)
	if t.needsResultType && !opts.OmitResultType {
		b.WriteString(resultTypeDef)
	}
	if t.needsOptionType && !opts.OmitOptionType {
		b.WriteString(optionTypeDef)
	}
	if t.needsOptionType && t.needsResultType && !opts.OmitOptionType && !opts.OmitResultType {
		b.WriteString(optionResultBridgeDef)
	}
	return b.String()
}

func (t *fwTranspiler) injectSupportCode(code string) string {
	if !t.needsBreaker && !t.needsThrottle && !t.needsFanIn && !t.needsUnsafeCast && !t.needsContainsHelper && !t.needsTryErrHelper && !t.needsColorHelper && !t.needsTimeBlock && !t.needsLogHelper && !t.needsCmdHelper && !t.needsFlagSliceHelper && !t.needsSQLHelper && !t.needsGSXHelper && !t.needsSelenaHelper && !t.needsElioHelper && len(t.hoistedRegexes) == 0 {
		return code
	}
	var b strings.Builder
	b.WriteString(code)
	for _, hr := range t.hoistedRegexes {
		b.WriteString("\nvar ")
		b.WriteString(hr.name)
		b.WriteString(" = regexp.MustCompile(")
		b.WriteString(strconv.Quote(hr.pattern))
		b.WriteString(")\n")
	}
	if t.needsBreaker {
		b.WriteString(breakerHelperDef)
	}
	if t.needsThrottle {
		b.WriteString(throttleHelperDef)
	}
	if t.needsFanIn {
		b.WriteString(fanInHelperDef)
	}
	if t.needsUnsafeCast {
		b.WriteString(unsafeCastHelperDef)
	}
	if t.needsContainsHelper {
		b.WriteString(containsHelperDef)
	}
	if t.needsTryErrHelper {
		b.WriteString(tryErrHelperDef)
	}
	if t.needsCmdHelper {
		b.WriteString(fwCmdHelperDef)
	}
	if t.needsFlagSliceHelper {
		b.WriteString(fwFlagSliceHelperDef)
	}
	if t.needsLogHelper {
		b.WriteString(t.buildLogHelper())
	}
	if t.needsColorHelper && !t.needsLogHelper {
		b.WriteString(fwcolorHelperDef)
	}
	if t.needsTimeBlock {
		b.WriteString(fwlogTimeHelperDef)
	}
	if t.needsSQLHelper {
		b.WriteString(fwSQLHelperDef)
	}
	if t.needsGSXHelper {
		b.WriteString(fwGSXHelperDef)
	}
	if t.needsSelenaHelper {
		b.WriteString(fwSelenaHelperDef)
	}
	if t.needsElioHelper {
		b.WriteString(fwElioHelperDef)
	}
	return b.String()
}

func importedPaths(code string) map[string]struct{} {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "generated.go", code, parser.ImportsOnly)
	if err == nil {
		imports := make(map[string]struct{}, len(file.Imports))
		for _, imp := range file.Imports {
			if imp == nil || imp.Path == nil {
				continue
			}
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			imports[path] = struct{}{}
		}
		return imports
	}

	imports := make(map[string]struct{})
	lines := strings.Split(code, "\n")
	inBlock := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case inBlock:
			if trimmed == ")" {
				inBlock = false
				continue
			}
			if path, ok := importPathFromLine(trimmed); ok {
				imports[path] = struct{}{}
			}
		case strings.HasPrefix(trimmed, "import ("):
			inBlock = true
		case strings.HasPrefix(trimmed, "import "):
			if path, ok := importPathFromLine(strings.TrimSpace(strings.TrimPrefix(trimmed, "import"))); ok {
				imports[path] = struct{}{}
			}
		}
	}
	return imports
}

func importPathFromLine(line string) (string, bool) {
	start := strings.IndexByte(line, '"')
	end := strings.LastIndexByte(line, '"')
	if start < 0 || end <= start {
		return "", false
	}
	path, err := strconv.Unquote(line[start : end+1])
	if err != nil {
		return "", false
	}
	return path, true
}

// injectImports adds required imports after transpilation.
// It appends to an existing import block when present, or inserts a new block
// after the package clause otherwise.
func (t *fwTranspiler) injectImports(code string) string {
	imported := importedPaths(code)

	var needed []string
	seenNeeded := make(map[string]bool)
	addNeeded := func(pkg string) {
		if _, ok := imported[pkg]; ok {
			return
		}
		quoted := strconv.Quote(pkg)
		if !seenNeeded[quoted] {
			seenNeeded[quoted] = true
			needed = append(needed, quoted)
		}
	}
	if t.needsReflect {
		addNeeded("reflect")
	}
	if t.needsFmt {
		addNeeded("fmt")
	}
	if t.needsJSON {
		addNeeded("encoding/json")
	}
	if t.needsUnsafe {
		addNeeded("unsafe")
	}
	if t.needsStrings {
		addNeeded("strings")
	}
	if t.needsSlices {
		addNeeded("slices")
	}
	if t.needsRuntime {
		addNeeded("runtime")
	}
	if t.needsOS {
		addNeeded("os")
	}
	if t.needsSyscall {
		addNeeded("syscall")
	}
	if t.needsSync {
		addNeeded("sync")
	}
	if t.needsTime {
		addNeeded("time")
	}
	if t.needsSlog {
		addNeeded("log/slog")
	}
	if t.needsContext {
		addNeeded("context")
	}
	if t.needsFlag {
		addNeeded("flag")
	}
	if t.needsCmdHelper {
		addNeeded("bytes")
		addNeeded("io")
		addNeeded("os/exec")
	}
	if t.needsRegexp {
		addNeeded("regexp")
	}
	if t.needsSQL {
		addNeeded("database/sql")
	}
	if t.needsHTML {
		addNeeded("html")
	}
	if t.needsMath {
		addNeeded("math")
	}
	if t.needsBinary {
		addNeeded("encoding/binary")
	}
	if t.needsGSXHelper {
		addNeeded("io")
		addNeeded("sort")
		addNeeded("strings")
	}
	if t.needsLogHelper {
		addNeeded("strings")
		addNeeded("sync")
	}
	for _, extraPath := range t.extraImports {
		addNeeded(extraPath)
	}
	if len(needed) == 0 {
		return code
	}

	if idx := strings.Index(code, "import ("); idx >= 0 {
		insertAt := idx + len("import (")
		var inject strings.Builder
		for _, imp := range needed {
			inject.WriteString("\n\t")
			inject.WriteString(imp)
		}
		return code[:insertAt] + inject.String() + code[insertAt:]
	}

	if idx := strings.Index(code, "import "); idx >= 0 {
		endIdx := strings.Index(code[idx:], "\n")
		if endIdx >= 0 {
			endIdx += idx
			var inject strings.Builder
			for _, imp := range needed {
				inject.WriteString("\nimport ")
				inject.WriteString(imp)
			}
			return code[:endIdx] + inject.String() + code[endIdx:]
		}
	}

	if idx := findPackageClauseEnd(code); idx >= 0 {
		var inject strings.Builder
		inject.WriteString("\n\nimport (")
		for _, imp := range needed {
			inject.WriteString("\n\t")
			inject.WriteString(imp)
		}
		inject.WriteString("\n)")
		return code[:idx] + inject.String() + code[idx:]
	}

	if idx := strings.Index(code, "\n"); idx >= 0 {
		var inject strings.Builder
		inject.WriteString("\n\nimport (")
		for _, imp := range needed {
			inject.WriteString("\n\t")
			inject.WriteString(imp)
		}
		inject.WriteString("\n)")
		return code[:idx] + inject.String() + code[idx:]
	}

	return code
}

const fwSQLHelperDef = `
type _fwSQLQuery struct {
	SQL  string
	Args []any
}

func _fwNewSQLQuery(query string, args ...any) *_fwSQLQuery {
	return &_fwSQLQuery{SQL: query, Args: args}
}

func (q *_fwSQLQuery) QuestionSQL() string {
	out := q.SQL
	for i := len(q.Args); i >= 1; i-- {
		out = strings.ReplaceAll(out, fmt.Sprintf("$%d", i), "?")
	}
	return out
}

func (q *_fwSQLQuery) Query(db *sql.DB) (*sql.Rows, error) {
	return db.Query(q.SQL, q.Args...)
}

func (q *_fwSQLQuery) QueryRow(db *sql.DB) *sql.Row {
	return db.QueryRow(q.SQL, q.Args...)
}

func (q *_fwSQLQuery) Exec(db *sql.DB) (sql.Result, error) {
	return db.Exec(q.SQL, q.Args...)
}

func (q *_fwSQLQuery) QueryContext(ctx context.Context, db *sql.DB) (*sql.Rows, error) {
	return db.QueryContext(ctx, q.SQL, q.Args...)
}

func (q *_fwSQLQuery) QueryRowContext(ctx context.Context, db *sql.DB) *sql.Row {
	return db.QueryRowContext(ctx, q.SQL, q.Args...)
}

func (q *_fwSQLQuery) ExecContext(ctx context.Context, db *sql.DB) (sql.Result, error) {
	return db.ExecContext(ctx, q.SQL, q.Args...)
}

func (q *_fwSQLQuery) Explain() string {
	return fmt.Sprintf("%s args=%v", q.SQL, q.Args)
}
`

const fwGSXHelperDef = `
type _fwGSXNode struct {
	Tag        string
	Attrs      [][2]string
	Children   []*_fwGSXNode
	Text       string
	Raw        bool
	IsFragment bool
}

var _fwGSXVoidTags = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

func _fwGSXElem(tag string, attrs [][2]string, children ...*_fwGSXNode) *_fwGSXNode {
	return &_fwGSXNode{Tag: tag, Attrs: attrs, Children: children}
}

func _fwGSXMergeAttrs(base [][2]string, spreads ...any) [][2]string {
	idxByKey := make(map[string]int, len(base))
	out := make([][2]string, 0, len(base))
	setAttr := func(k, v string) {
		if k == "" {
			return
		}
		if idx, exists := idxByKey[k]; exists {
			out[idx][1] = v
			return
		}
		idxByKey[k] = len(out)
		out = append(out, [2]string{k, v})
	}
	for _, pair := range base {
		setAttr(pair[0], pair[1])
	}
	for _, sp := range spreads {
		switch m := sp.(type) {
		case [][2]string:
			for _, pair := range m {
				setAttr(pair[0], pair[1])
			}
		case map[string]string:
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				setAttr(k, m[k])
			}
		case map[string]any:
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if b, ok := m[k].(bool); ok {
					if b {
						setAttr(k, "true")
					} else {
						setAttr(k, "false")
					}
					continue
				}
				setAttr(k, fmt.Sprint(m[k]))
			}
		}
	}
	return out
}

func _fwGSXFragment(children ...*_fwGSXNode) *_fwGSXNode {
	return &_fwGSXNode{IsFragment: true, Children: children}
}

func _fwGSXText(v any) *_fwGSXNode {
	if v == nil {
		return &_fwGSXNode{IsFragment: true}
	}
	if n, ok := v.(*_fwGSXNode); ok {
		return n
	}
	return &_fwGSXNode{Text: fmt.Sprint(v)}
}

func _fwGSXRawText(s string) *_fwGSXNode {
	return &_fwGSXNode{Text: s, Raw: true}
}

func _fwGSXNodeFromAny(v any) *_fwGSXNode {
	if v == nil {
		return &_fwGSXNode{IsFragment: true}
	}
	switch x := v.(type) {
	case *_fwGSXNode:
		if x == nil {
			return &_fwGSXNode{IsFragment: true}
		}
		return x
	case []*_fwGSXNode:
		return _fwGSXFragment(x...)
	case string:
		return &_fwGSXNode{Text: x}
	default:
		return &_fwGSXNode{Text: fmt.Sprint(x)}
	}
}

func (n *_fwGSXNode) WriteTo(w io.Writer) (int64, error) {
	if n == nil {
		return 0, nil
	}
	var total int64
	writeStr := func(s string) error {
		if s == "" {
			return nil
		}
		k, err := io.WriteString(w, s)
		total += int64(k)
		return err
	}
	if n.IsFragment {
		for _, ch := range n.Children {
			k, err := ch.WriteTo(w)
			total += k
			if err != nil {
				return total, err
			}
		}
		return total, nil
	}
	if n.Tag == "" {
		if n.Raw {
			return total, writeStr(n.Text)
		}
		return total, writeStr(html.EscapeString(n.Text))
	}
	if err := writeStr("<" + n.Tag); err != nil {
		return total, err
	}
	for _, attr := range n.Attrs {
		if attr[0] == "" {
			continue
		}
		if attr[1] == "true" {
			if err := writeStr(" " + html.EscapeString(attr[0])); err != nil {
				return total, err
			}
			continue
		}
		if attr[1] == "false" {
			continue
		}
		if err := writeStr(" " + html.EscapeString(attr[0]) + "=\"" + html.EscapeString(attr[1]) + "\""); err != nil {
			return total, err
		}
	}
	if err := writeStr(">"); err != nil {
		return total, err
	}
	if _fwGSXVoidTags[strings.ToLower(n.Tag)] {
		return total, nil
	}
	for _, ch := range n.Children {
		k, err := ch.WriteTo(w)
		total += k
		if err != nil {
			return total, err
		}
	}
	return total, writeStr("</" + n.Tag + ">")
}

func (n *_fwGSXNode) Render() string {
	var b strings.Builder
	_, _ = n.WriteTo(&b)
	return b.String()
}

func (n *_fwGSXNode) String() string {
	return n.Render()
}
`

const fwSelenaHelperDef = `
type _fwSelenaParam struct {
	Name     string
	Type     string
	Offset   int
	Size     int
	Align    int
	Defaults []float32
}

type _fwSelenaShader struct {
	Name        string
	WGSL        string
	GLSL        string
	Metal       string
	GLES        string
	UniformSize int
	Params      []_fwSelenaParam
}

func (s *_fwSelenaShader) Pack(values map[string]any) ([]byte, error) {
	buf := make([]byte, s.UniformSize)
	for _, p := range s.Params {
		if p.Size == 0 {
			continue
		}
		if len(p.Defaults) > 0 {
			_ = _fwWriteStd140Value(buf[p.Offset:p.Offset+p.Size], p.Type, p.Defaults)
		}
		val, ok := values[p.Name]
		if !ok {
			continue
		}
		if err := _fwWriteStd140Value(buf[p.Offset:p.Offset+p.Size], p.Type, val); err != nil {
			return nil, fmt.Errorf("param %s: %w", p.Name, err)
		}
	}
	return buf, nil
}

func _fwWriteStd140Value(dst []byte, typ string, val any) error {
	putF32 := func(idx int, v float32) {
		if (idx+1)*4 <= len(dst) {
			binary.LittleEndian.PutUint32(dst[idx*4:], math.Float32bits(v))
		}
	}
	toF32 := func(v any) (float32, bool) {
		switch x := v.(type) {
		case float32:
			return x, true
		case float64:
			return float32(x), true
		case int:
			return float32(x), true
		case int64:
			return float32(x), true
		case uint32:
			return float32(x), true
		}
		return 0, false
	}
	switch v := val.(type) {
	case int:
		if typ == "int" || typ == "i32" || typ == "bool" {
			binary.LittleEndian.PutUint32(dst[0:], uint32(int32(v)))
			return nil
		}
		putF32(0, float32(v))
		return nil
	case int32:
		if typ == "int" || typ == "i32" || typ == "bool" {
			binary.LittleEndian.PutUint32(dst[0:], uint32(v))
			return nil
		}
		putF32(0, float32(v))
		return nil
	case bool:
		if v {
			binary.LittleEndian.PutUint32(dst[0:], 1)
		}
		return nil
	case float32, float64:
		f, _ := toF32(v)
		putF32(0, f)
		return nil
	case [2]float32:
		putF32(0, v[0])
		putF32(1, v[1])
		return nil
	case [3]float32:
		putF32(0, v[0])
		putF32(1, v[1])
		putF32(2, v[2])
		return nil
	case [4]float32:
		putF32(0, v[0])
		putF32(1, v[1])
		putF32(2, v[2])
		putF32(3, v[3])
		return nil
	case [9]float32:
		// std140 mat3 packs 3 vec3 columns at 16-byte stride (48 bytes)
		for col := 0; col < 3; col++ {
			for row := 0; row < 3; row++ {
				putF32(col*4+row, v[col*3+row])
			}
		}
		return nil
	case [12]float32:
		for i, x := range v {
			putF32(i, x)
		}
		return nil
	case [16]float32:
		for i, x := range v {
			putF32(i, x)
		}
		return nil
	case []float32:
		for i, x := range v {
			putF32(i, x)
		}
		return nil
	case []float64:
		for i, x := range v {
			putF32(i, float32(x))
		}
		return nil
	case []any:
		for i, elem := range v {
			f, ok := toF32(elem)
			if !ok {
				return fmt.Errorf("non-numeric element in slice")
			}
			putF32(i, f)
		}
		return nil
	default:
		return fmt.Errorf("unsupported value type %T for %s", val, typ)
	}
}
`

const fwElioHelperDef = `
type _fwElioBinding struct {
	Group   int
	Binding int
	Space   string
	Access  string
	Name    string
	Type    string
}

type _fwElioKernel struct {
	Name           string
	Workgroup      [3]uint32
	Bindings       []_fwElioBinding
	GatherEligible bool
	GatherReasons  []string
	WGSL           string
	GLSL           string
	Metal          string
}

func (k *_fwElioKernel) DispatchGroups(totalX, totalY, totalZ uint32) [3]uint32 {
	ceilDiv := func(total, wg uint32) uint32 {
		if total == 0 {
			return 0
		}
		if wg == 0 {
			wg = 1
		}
		return (total + wg - 1) / wg
	}
	return [3]uint32{
		ceilDiv(totalX, k.Workgroup[0]),
		ceilDiv(totalY, k.Workgroup[1]),
		ceilDiv(totalZ, k.Workgroup[2]),
	}
}

func (k *_fwElioKernel) ValidateDispatch(totalX, totalY, totalZ uint32) error {
	if k.Workgroup[0] == 0 || k.Workgroup[1] == 0 || k.Workgroup[2] == 0 {
		return fmt.Errorf("elio kernel %s has zero workgroup dimension", k.Name)
	}
	if totalX == 0 && totalY == 0 && totalZ == 0 {
		return fmt.Errorf("elio kernel %s: zero-sized dispatch", k.Name)
	}
	return nil
}
`

func findPackageClauseEnd(code string) int {
	offset := 0
	for offset < len(code) {
		nextNL := strings.IndexByte(code[offset:], '\n')
		lineEnd := len(code)
		if nextNL >= 0 {
			lineEnd = offset + nextNL
		}
		trimmed := strings.TrimSpace(code[offset:lineEnd])
		if strings.HasPrefix(trimmed, "package ") {
			return lineEnd
		}
		if nextNL < 0 {
			break
		}
		offset = lineEnd + 1
	}
	return -1
}
