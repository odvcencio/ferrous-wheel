package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Handler handles an HTTP request and optionally returns an error.
// Returned *HTTPError values are serialized as {"error": msg} with their status code;
// unexpected errors are logged and mapped to HTTP 500.
type Handler func(*Context) error

// Middleware wraps a Handler.
type Middleware func(Handler) Handler

// HTTPError represents an explicit HTTP failure response returned by a Handler.
type HTTPError struct {
	Status  int
	Message string
	Err     error
}

func (e *HTTPError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return http.StatusText(e.Status)
}

func (e *HTTPError) Unwrap() error {
	return e.Err
}

// Err constructs an *HTTPError for status and message.
func Err(status int, msg string) *HTTPError {
	return &HTTPError{Status: status, Message: msg}
}

// Option configures an App.
type Option func(*App)

// WithLogger overrides the logger used for request logs and error reporting.
// When unset, App uses slog.Default() so Ferrous Wheel's log.config! applies automatically.
func WithLogger(logger *slog.Logger) Option {
	return func(a *App) {
		a.logger = logger
	}
}

// WithoutLogging disables automatic structured request logging.
func WithoutLogging() Option {
	return func(a *App) {
		a.disableLog = true
	}
}

// WithoutRecovery disables automatic panic recovery.
func WithoutRecovery() Option {
	return func(a *App) {
		a.disableRecovery = true
	}
}

// WithCORS enables app-wide CORS headers and handles OPTIONS preflight requests.
// Defaults to "*" when no origins are supplied.
func WithCORS(origins ...string) Option {
	return func(a *App) {
		a.corsEnabled = true
		a.corsOrigins = append([]string(nil), origins...)
	}
}

// CORS returns middleware adding CORS headers and answering OPTIONS preflight requests.
func CORS(origins ...string) Middleware {
	allowed := append([]string(nil), origins...)
	return func(next Handler) Handler {
		return func(c *Context) error {
			applyCORSHeaders(c.Writer, c.Request, allowed)
			if c.Request.Method == http.MethodOptions {
				return c.NoContent()
			}
			return next(c)
		}
	}
}

// Timeout wraps each request's context with context.WithTimeout(ctx, d).
func Timeout(d time.Duration) Middleware {
	return func(next Handler) Handler {
		return func(c *Context) error {
			ctx, cancel := context.WithTimeout(c.Context(), d)
			defer cancel()
			c.Request = c.Request.WithContext(ctx)
			return next(c)
		}
	}
}

// BearerAuth validates Authorization: Bearer <token> using validate, returning 401 on failure.
func BearerAuth(validate func(token string) bool) Middleware {
	return func(next Handler) Handler {
		return func(c *Context) error {
			auth := c.Header("Authorization")
			if len(auth) < 7 || !strings.EqualFold(auth[:7], "Bearer ") {
				c.SetHeader("WWW-Authenticate", "Bearer")
				return Err(http.StatusUnauthorized, "unauthorized")
			}
			token := strings.TrimSpace(auth[7:])
			if token == "" || validate == nil || !validate(token) {
				c.SetHeader("WWW-Authenticate", "Bearer")
				return Err(http.StatusUnauthorized, "unauthorized")
			}
			return next(c)
		}
	}
}

// App is a lightweight stdlib-backed HTTP router implementing http.Handler.
type App struct {
	mux             *http.ServeMux
	middleware      []Middleware
	logger          *slog.Logger
	disableLog      bool
	disableRecovery bool
	corsEnabled     bool
	corsOrigins     []string
	MaxBodyBytes    int64
}

// New creates a configured *App.
func New(opts ...Option) *App {
	app := &App{
		mux: http.NewServeMux(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(app)
		}
	}
	return app
}

// Use appends app-wide middleware executed for all matched routes.
func (a *App) Use(mw ...Middleware) {
	a.middleware = append(a.middleware, mw...)
}

// Group creates a route group sharing a path prefix and optional middleware.
func (a *App) Group(prefix string, mw ...Middleware) *Group {
	g := &Group{
		app:    a,
		prefix: normalizePrefix(prefix),
	}
	g.middleware = append(g.middleware, mw...)
	return g
}

// Get registers a GET route.
func (a *App) Get(pattern string, h Handler, mw ...Middleware) {
	a.register("GET", pattern, h, mw)
}

// Post registers a POST route.
func (a *App) Post(pattern string, h Handler, mw ...Middleware) {
	a.register("POST", pattern, h, mw)
}

// Put registers a PUT route.
func (a *App) Put(pattern string, h Handler, mw ...Middleware) {
	a.register("PUT", pattern, h, mw)
}

// Patch registers a PATCH route.
func (a *App) Patch(pattern string, h Handler, mw ...Middleware) {
	a.register("PATCH", pattern, h, mw)
}

// Delete registers a DELETE route.
func (a *App) Delete(pattern string, h Handler, mw ...Middleware) {
	a.register("DELETE", pattern, h, mw)
}

// Options registers an OPTIONS route.
func (a *App) Options(pattern string, h Handler, mw ...Middleware) {
	a.register("OPTIONS", pattern, h, mw)
}

// Static serves files from dir under URL prefix using os.OpenRoot so symlinks cannot escape dir.
func (a *App) Static(prefix, dir string) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		cleanPrefix := normalizePrefix(prefix)
		a.register(http.MethodGet, cleanPrefix+"/", func(c *Context) error {
			return Err(http.StatusInternalServerError, "static root unavailable")
		}, nil)
		return
	}
	a.StaticFS(prefix, root.FS())
}

// StaticFS serves files from fsys under URL prefix.
func (a *App) StaticFS(prefix string, fsys fs.FS) {
	cleanPrefix := normalizePrefix(prefix)
	handler := http.FileServerFS(fsys)
	if cleanPrefix != "" {
		handler = http.StripPrefix(cleanPrefix, handler)
	}
	a.register(http.MethodGet, cleanPrefix+"/", func(c *Context) error { handler.ServeHTTP(c.Writer, c.Request); return nil }, nil)
}

// Handle registers a route pattern (e.g. "GET /health" or "/health").
func (a *App) Handle(pattern string, h Handler, mw ...Middleware) {
	a.register("", pattern, h, mw)
}

// ServeHTTP dispatches the request through registered routes.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if a.corsEnabled {
		applyCORSHeaders(w, r, a.corsOrigins)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	a.mux.ServeHTTP(w, r)
}

// ListenContext serves until ctx is canceled, then gracefully shuts down.
func (a *App) ListenContext(ctx context.Context, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: a, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			_ = srv.Close()
			return err
		}
		err := <-errCh
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// Listen starts an HTTP server on addr and shuts down cleanly on SIGINT/SIGTERM.
func (a *App) Listen(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           a,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	logger := a.activeLogger()
	logger.Info("listening", "addr", addr)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutCtx); err != nil {
			_ = srv.Close()
		}
		return <-errCh
	case serveErr := <-errCh:
		return serveErr
	}
}

func (a *App) activeLogger() *slog.Logger {
	if a.logger != nil {
		return a.logger
	}
	return slog.Default()
}

func (a *App) register(method, pattern string, h Handler, mw []Middleware) {
	fullPattern := formatMethodPattern(method, pattern)
	routeMW := make([]Middleware, 0, len(mw))
	routeMW = append(routeMW, mw...)

	a.mux.HandleFunc(fullPattern, func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		ctx := &Context{
			Writer:  sw,
			Request: r,
			app:     a,
		}
		start := time.Now()
		logger := a.activeLogger()

		chain := h
		for i := len(routeMW) - 1; i >= 0; i-- {
			chain = routeMW[i](chain)
		}
		for i := len(a.middleware) - 1; i >= 0; i-- {
			chain = a.middleware[i](chain)
		}

		dispatch := func() (err error) {
			if !a.disableRecovery {
				defer func() {
					if rec := recover(); rec != nil {
						if rec == http.ErrAbortHandler {
							panic(rec)
						}
						logger.Error("panic recovered", "method", r.Method, "path", r.URL.Path, "panic", rec, "stack", string(debug.Stack()))
						err = Err(http.StatusInternalServerError, "internal server error")
					}
				}()
			}
			return chain(ctx)
		}

		if err := dispatch(); err != nil && !sw.wrote {
			var he *HTTPError
			if errors.As(err, &he) {
				status := he.Status
				if status == 0 {
					status = http.StatusInternalServerError
				}
				_ = ctx.JSON(map[string]string{"error": he.Error()}, status)
			} else {
				logger.Error("handler error", "method", r.Method, "path", r.URL.Path, "err", err)
				_ = ctx.JSON(map[string]string{"error": "internal server error"}, http.StatusInternalServerError)
			}
		}

		if !a.disableLog {
			logger.Info("request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", sw.status,
				"us", time.Since(start).Microseconds(),
			)
		}
	})
}

// Group scopes routes and middleware under a shared path prefix.
type Group struct {
	app        *App
	prefix     string
	middleware []Middleware
}

// Use appends middleware scoped to this group.
func (g *Group) Use(mw ...Middleware) {
	g.middleware = append(g.middleware, mw...)
}

// Group creates a nested sub-group inheriting this group's prefix and middleware.
func (g *Group) Group(prefix string, mw ...Middleware) *Group {
	combined := make([]Middleware, 0, len(g.middleware)+len(mw))
	combined = append(combined, g.middleware...)
	combined = append(combined, mw...)
	return &Group{
		app:        g.app,
		prefix:     joinPrefix(g.prefix, prefix),
		middleware: combined,
	}
}

func (g *Group) combinedMW(mw []Middleware) []Middleware {
	out := make([]Middleware, 0, len(g.middleware)+len(mw))
	out = append(out, g.middleware...)
	out = append(out, mw...)
	return out
}

func (g *Group) Get(pattern string, h Handler, mw ...Middleware) {
	g.app.register("GET", joinPrefix(g.prefix, pattern), h, g.combinedMW(mw))
}

func (g *Group) Post(pattern string, h Handler, mw ...Middleware) {
	g.app.register("POST", joinPrefix(g.prefix, pattern), h, g.combinedMW(mw))
}

func (g *Group) Put(pattern string, h Handler, mw ...Middleware) {
	g.app.register("PUT", joinPrefix(g.prefix, pattern), h, g.combinedMW(mw))
}

func (g *Group) Patch(pattern string, h Handler, mw ...Middleware) {
	g.app.register("PATCH", joinPrefix(g.prefix, pattern), h, g.combinedMW(mw))
}

func (g *Group) Delete(pattern string, h Handler, mw ...Middleware) {
	g.app.register("DELETE", joinPrefix(g.prefix, pattern), h, g.combinedMW(mw))
}

func (g *Group) Options(pattern string, h Handler, mw ...Middleware) {
	g.app.register("OPTIONS", joinPrefix(g.prefix, pattern), h, g.combinedMW(mw))
}

func (g *Group) Handle(pattern string, h Handler, mw ...Middleware) {
	method, pathPart := splitMethodPattern(pattern)
	g.app.register(method, joinPrefix(g.prefix, pathPart), h, g.combinedMW(mw))
}

// Context wraps the HTTP ResponseWriter and *http.Request with concise helpers.
type Context struct {
	Writer  http.ResponseWriter
	Request *http.Request
	app     *App
}

// Context returns the request context.
func (c *Context) Context() context.Context {
	return c.Request.Context()
}

// Param returns the named Go 1.22+ ServeMux path parameter.
func (c *Context) Param(name string) string {
	return c.Request.PathValue(name)
}

// ParamInt parses the named path parameter as an integer or returns a 400 *HTTPError.
func (c *Context) ParamInt(name string) (int, error) {
	raw := c.Request.PathValue(name)
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, &HTTPError{
			Status:  http.StatusBadRequest,
			Message: fmt.Sprintf("invalid %s: %q", name, raw),
			Err:     err,
		}
	}
	return v, nil
}

// Query returns a query parameter or an optional default value when empty/missing.
func (c *Context) Query(name string, fallback ...string) string {
	v := c.Request.URL.Query().Get(name)
	if v == "" && len(fallback) > 0 {
		return fallback[0]
	}
	return v
}

// QueryInt parses an integer query parameter, returning fallback when missing.
func (c *Context) QueryInt(name string, fallback int) (int, error) {
	raw := strings.TrimSpace(c.Request.URL.Query().Get(name))
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, &HTTPError{
			Status:  http.StatusBadRequest,
			Message: fmt.Sprintf("invalid query %s: %q", name, raw),
			Err:     err,
		}
	}
	return v, nil
}

// Header returns a request header value.
func (c *Context) Header(name string) string {
	return c.Request.Header.Get(name)
}

// SetHeader sets a response header value.
func (c *Context) SetHeader(name, value string) {
	c.Writer.Header().Set(name, value)
}

// Bind decodes a JSON request body into dst, returning a 400 *HTTPError on failure.
func (c *Context) Bind(dst any) error {
	if c.Request.Body == nil {
		return Err(http.StatusBadRequest, "empty request body")
	}
	limit := int64(10 << 20)
	if c.app != nil && c.app.MaxBodyBytes > 0 {
		limit = c.app.MaxBodyBytes
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	dec := json.NewDecoder(c.Request.Body)
	if err := dec.Decode(dst); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return Err(http.StatusRequestEntityTooLarge, "request body too large")
		}
		if errors.Is(err, io.EOF) {
			return Err(http.StatusBadRequest, "empty request body")
		}
		return &HTTPError{
			Status:  http.StatusBadRequest,
			Message: fmt.Sprintf("bad json: %v", err),
			Err:     err,
		}
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return Err(http.StatusRequestEntityTooLarge, "request body too large")
		}
		return Err(http.StatusBadRequest, "bad json: unexpected trailing data")
	}
	if v, ok := dst.(interface{ Validate() error }); ok {
		if err := v.Validate(); err != nil {
			return Err(http.StatusBadRequest, err.Error())
		}
	}
	return nil
}

// Bind decodes a JSON request body from c into a fresh value of T.
func Bind[T any](c *Context) (T, error) {
	var dst T
	if err := c.Bind(&dst); err != nil {
		return dst, err
	}
	return dst, nil
}

// JSON writes a JSON response with status (defaulting to 200 OK).
func (c *Context) JSON(body any, status ...int) error {
	code := http.StatusOK
	if len(status) > 0 && status[0] > 0 {
		code = status[0]
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.Writer.Header().Set("Content-Type", "application/json")
	c.Writer.WriteHeader(code)
	_, err = c.Writer.Write(data)
	return err
}

// Created writes a 201 Created JSON response.
func (c *Context) Created(body any) error {
	return c.JSON(body, http.StatusCreated)
}

// NoContent writes a 204 No Content response.
func (c *Context) NoContent() error {
	c.Writer.WriteHeader(http.StatusNoContent)
	return nil
}

// Text writes a plain text response with status (defaulting to 200 OK).
func (c *Context) Text(body string, status ...int) error {
	code := http.StatusOK
	if len(status) > 0 && status[0] > 0 {
		code = status[0]
	}
	c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.Writer.WriteHeader(code)
	_, err := io.WriteString(c.Writer, body)
	return err
}

// HTML writes an HTML response with status (defaulting to 200 OK).
func (c *Context) HTML(body string, status ...int) error {
	code := http.StatusOK
	if len(status) > 0 && status[0] > 0 {
		code = status[0]
	}
	c.Writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.Writer.WriteHeader(code)
	_, err := io.WriteString(c.Writer, body)
	return err
}

// Component renders a component or GoSX node (implementing io.WriterTo) as an HTML response.
func (c *Context) Component(node interface {
	WriteTo(io.Writer) (int64, error)
}, status ...int) error {
	code := http.StatusOK
	if len(status) > 0 && status[0] > 0 {
		code = status[0]
	}
	c.Writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.Writer.WriteHeader(code)
	if node == nil {
		return nil
	}
	_, err := node.WriteTo(c.Writer)
	return err
}

// BadRequest returns a 400 *HTTPError.
func (c *Context) BadRequest(msg string) error {
	return Err(http.StatusBadRequest, msg)
}

// NotFound returns a 404 *HTTPError.
func (c *Context) NotFound(msg string) error {
	return Err(http.StatusNotFound, msg)
}

// Error returns an *HTTPError with the given HTTP status code and message.
func (c *Context) Error(status int, msg string) error {
	return Err(status, msg)
}

// Redirect writes an HTTP redirect response (defaulting to 302 Found).
func (c *Context) Redirect(targetURL string, status ...int) error {
	code := http.StatusFound
	if len(status) > 0 && status[0] > 0 {
		code = status[0]
	}
	http.Redirect(c.Writer, c.Request, targetURL, code)
	return nil
}

// FormValue returns the named URL query or form parameter value.
func (c *Context) FormValue(name string) string {
	if c.Request.Body != nil && c.Request.Form == nil && c.Request.PostForm == nil {
		limit := int64(10 << 20)
		if c.app != nil && c.app.MaxBodyBytes > 0 {
			limit = c.app.MaxBodyBytes
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	}
	return c.Request.FormValue(name)
}

// SSE streams Server-Sent Events to the client until stream returns.
func (c *Context) SSE(stream func(send func(event string, data any) error) error) error {
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(c.Writer)
	_ = rc.Flush()

	send := func(event string, data any) error {
		if err := c.Request.Context().Err(); err != nil {
			return err
		}
		var b strings.Builder
		if event != "" {
			clean := strings.ReplaceAll(strings.ReplaceAll(event, "\r", ""), "\n", " ")
			b.WriteString("event: ")
			b.WriteString(clean)
			b.WriteByte('\n')
		}
		switch v := data.(type) {
		case string:
			norm := strings.ReplaceAll(strings.ReplaceAll(v, "\r\n", "\n"), "\r", "\n")
			for _, line := range strings.Split(norm, "\n") {
				b.WriteString("data: ")
				b.WriteString(line)
				b.WriteByte('\n')
			}
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			b.WriteString("data: ")
			b.Write(raw)
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
		if _, err := io.WriteString(c.Writer, b.String()); err != nil {
			return err
		}
		if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		return nil
	}
	return stream(send)
}

func applyCORSHeaders(w http.ResponseWriter, r *http.Request, origins []string) {
	allowOrigin := "*"
	if len(origins) > 0 {
		hasWildcard := false
		reqOrigin := r.Header.Get("Origin")
		allowOrigin = ""
		for _, o := range origins {
			if o == "*" {
				hasWildcard = true
				if allowOrigin == "" {
					allowOrigin = o
				}
			} else if reqOrigin != "" && o == reqOrigin && allowOrigin == "" {
				allowOrigin = o
			}
		}
		if !hasWildcard {
			w.Header().Add("Vary", "Origin")
		}
	}
	if allowOrigin == "" {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", allowOrigin)
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
}

type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status = code
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.status = http.StatusOK
		w.wrote = true
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func formatMethodPattern(method, pattern string) string {
	p := strings.TrimSpace(pattern)
	if method == "" {
		return p
	}
	return method + " " + p
}

func splitMethodPattern(pattern string) (string, string) {
	p := strings.TrimSpace(pattern)
	if idx := strings.IndexByte(p, ' '); idx > 0 {
		return p[:idx], strings.TrimSpace(p[idx+1:])
	}
	return "", p
}

func normalizePrefix(prefix string) string {
	p := strings.TrimSpace(prefix)
	if p == "" || p == "/" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return strings.TrimRight(p, "/")
}

func joinPrefix(prefix, pathPart string) string {
	p := normalizePrefix(prefix)
	sub := strings.TrimSpace(pathPart)
	if sub == "" || sub == "/" {
		if p == "" {
			return "/"
		}
		return p
	}
	if !strings.HasPrefix(sub, "/") {
		sub = "/" + sub
	}
	return p + sub
}
