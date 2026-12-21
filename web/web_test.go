package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestAppRoutingAndResponses(t *testing.T) {
	app := New(WithoutLogging())

	type createReq struct {
		Title string `json:"title"`
	}

	var mwOrder []string
	app.Use(func(next Handler) Handler {
		return func(c *Context) error {
			mwOrder = append(mwOrder, "app-before")
			err := next(c)
			mwOrder = append(mwOrder, "app-after")
			return err
		}
	})

	app.Get("/health", func(c *Context) error {
		return c.JSON(map[string]any{"ok": true, "tag": c.Query("tag", "default")})
	})

	api := app.Group("/api", func(next Handler) Handler {
		return func(c *Context) error {
			mwOrder = append(mwOrder, "group")
			c.SetHeader("X-API", "v1")
			return next(c)
		}
	})

	api.Post("/tasks", func(c *Context) error {
		req, err := Bind[createReq](c)
		if err != nil {
			return err
		}
		if strings.TrimSpace(req.Title) == "" {
			return c.BadRequest("title is required")
		}
		return c.Created(map[string]string{"title": req.Title})
	})

	api.Get("/tasks/{id}", func(c *Context) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		if id == 999 {
			return c.NotFound("task 999 not found")
		}
		return c.JSON(map[string]int{"id": id})
	})

	app.Get("/boom", func(c *Context) error {
		return errors.New("db offline")
	})

	app.Get("/panic", func(c *Context) error {
		panic("kaboom")
	})

	// 1. /health with default query
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health status = %d, want 200", rec.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if health["ok"] != true || health["tag"] != "default" {
		t.Fatalf("unexpected health body: %v", health)
	}

	// 2. Group POST create + validation
	mwOrder = nil
	req = httptest.NewRequest(http.MethodPost, "/api/tasks", bytes.NewBufferString(`{"title":"ship web"}`))
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/tasks status = %d, want 201", rec.Code)
	}
	if rec.Header().Get("X-API") != "v1" {
		t.Fatalf("expected X-API=v1 header, got %q", rec.Header().Get("X-API"))
	}
	if got := strings.Join(mwOrder, ","); got != "app-before,group,app-after" {
		t.Fatalf("middleware order = %q, want app-before,group,app-after", got)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/tasks", bytes.NewBufferString(`{"title":"   "}`))
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST invalid title status = %d, want 400", rec.Code)
	}

	// 3. ParamInt error + 404
	req = httptest.NewRequest(http.MethodGet, "/api/tasks/abc", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("GET /api/tasks/abc status = %d, want 400", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/tasks/999", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/tasks/999 status = %d, want 404", rec.Code)
	}

	// 4. Unexpected error & panic recovery both return 500 JSON
	for _, path := range []string{"/boom", "/panic"} {
		req = httptest.NewRequest(http.MethodGet, path, nil)
		rec = httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET %s status = %d, want 500", path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "internal server error") {
			t.Fatalf("GET %s body = %q", path, rec.Body.String())
		}
	}
}

func TestAppCORSAuthTimeoutStaticRedirectSSE(t *testing.T) {
	app := New(WithoutLogging(), WithCORS())

	app.Use(Timeout(2 * time.Second))

	app.Post("/items", func(c *Context) error {
		return c.Created(map[string]bool{"created": true})
	})

	protected := app.Group("/admin", BearerAuth(func(tok string) bool {
		return tok == "secret-token"
	}))
	protected.Get("/status", func(c *Context) error {
		_, hasDeadline := c.Context().Deadline()
		return c.JSON(map[string]bool{"ok": true, "deadline": hasDeadline})
	})

	app.Get("/old", func(c *Context) error {
		return c.Redirect("/new")
	})

	app.Get("/events", func(c *Context) error {
		return c.SSE(func(send func(event string, data any) error) error {
			if err := send("ping", "hello"); err != nil {
				return err
			}
			return send("update", map[string]int{"count": 3})
		})
	})

	app.StaticFS("/assets", fstest.MapFS{
		"app.txt": &fstest.MapFile{Data: []byte("asset-ok")},
	})

	// 1. CORS preflight on POST-only route
	req := httptest.NewRequest(http.MethodOptions, "/items", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS /items status = %d, want 204", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("missing CORS allow-origin header: %v", rec.Header())
	}

	// 2. BearerAuth 401 & 200 (with Timeout deadline)
	req = httptest.NewRequest(http.MethodGet, "/admin/status", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/admin/status", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deadline":true`) {
		t.Fatalf("authenticated status = %d, body = %q", rec.Code, rec.Body.String())
	}

	// 3. Redirect
	req = httptest.NewRequest(http.MethodGet, "/old", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/new" {
		t.Fatalf("redirect status = %d location = %q", rec.Code, rec.Header().Get("Location"))
	}

	// 4. StaticFS
	req = httptest.NewRequest(http.MethodGet, "/assets/app.txt", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "asset-ok" {
		t.Fatalf("static status = %d body = %q", rec.Code, rec.Body.String())
	}

	// 5. SSE
	req = httptest.NewRequest(http.MethodGet, "/events", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("sse status = %d ct = %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	wantSSE := "event: ping\ndata: hello\n\nevent: update\ndata: {\"count\":3}\n\n"
	if rec.Body.String() != wantSSE {
		t.Fatalf("sse body = %q, want %q", rec.Body.String(), wantSSE)
	}
}

type validatedSignupReq struct {
	Age  int    `json:"age"`
	Name string `json:"name"`
}

func (r validatedSignupReq) Validate() error {
	if r.Age < 18 {
		return errors.New("age must be >= 18")
	}
	if strings.TrimSpace(r.Name) == "" {
		return errors.New("name must be non-empty")
	}
	return nil
}

func TestContextBindInvokesValidate(t *testing.T) {
	app := New(WithoutLogging())
	app.Post("/signup", func(c *Context) error {
		req, err := Bind[validatedSignupReq](c)
		if err != nil {
			return err
		}
		return c.JSON(req, http.StatusOK)
	})

	// 1. Invalid payload triggers Validate() error -> 400 Bad Request
	badBody, _ := json.Marshal(validatedSignupReq{Age: 12, Name: "Ada"})
	req := httptest.NewRequest(http.MethodPost, "/signup", bytes.NewReader(badBody))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "age must be") {
		t.Fatalf("invalid signup = (%d, %q), want 400 with validation error", rec.Code, rec.Body.String())
	}

	// 2. Valid payload passes Validate() -> 200 OK
	okBody, _ := json.Marshal(validatedSignupReq{Age: 28, Name: "Grace"})
	req = httptest.NewRequest(http.MethodPost, "/signup", bytes.NewReader(okBody))
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"Grace"`) {
		t.Fatalf("valid signup = (%d, %q), want 200 OK", rec.Code, rec.Body.String())
	}
}

type mockWriterComponent string

func (m mockWriterComponent) WriteTo(w io.Writer) (int64, error) {
	n, err := io.WriteString(w, string(m))
	return int64(n), err
}

func TestContextComponentStreaming(t *testing.T) {
	app := New(WithoutLogging())
	app.Get("/page", func(c *Context) error {
		return c.Component(mockWriterComponent("<h1>Hello</h1>"), http.StatusCreated)
	})
	req := httptest.NewRequest(http.MethodGet, "/page", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("content-type = %q, want text/html", ct)
	}
	if rec.Body.String() != "<h1>Hello</h1>" {
		t.Fatalf("body = %q, want <h1>Hello</h1>", rec.Body.String())
	}
}

func TestWebHardening(t *testing.T) {
	app := New(WithoutLogging(), WithCORS("https://good.example"))
	app.MaxBodyBytes = 32

	app.Post("/bind", func(c *Context) error {
		var dst map[string]any
		if err := c.Bind(&dst); err != nil {
			return err
		}
		return c.JSON(dst)
	})
	app.Post("/form", func(c *Context) error {
		return c.Text(c.FormValue("k"))
	})
	app.Get("/badjson", func(c *Context) error {
		return c.JSON(make(chan int))
	})
	app.Get("/abort", func(c *Context) error {
		panic(http.ErrAbortHandler)
	})
	app.Get("/sse-crlf", func(c *Context) error {
		return c.SSE(func(send func(event string, data any) error) error {
			return send("msg", "a\r\nb\rc\nd")
		})
	})

	// 1. Bind oversized -> 413
	req := httptest.NewRequest(http.MethodPost, "/bind", strings.NewReader(`{"x":"`+strings.Repeat("a", 64)+`"}`))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized bind status = %d, want 413", rec.Code)
	}

	// 2. Bind trailing JSON tokens -> 400
	req = httptest.NewRequest(http.MethodPost, "/bind", strings.NewReader(`{"a":1}{"b":2}`))
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("trailing json bind status = %d, want 400", rec.Code)
	}

	// 3. JSON marshal error returns 500 instead of swallowing after 200 header
	req = httptest.NewRequest(http.MethodGet, "/badjson", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("badjson status = %d, want 500", rec.Code)
	}

	// 4. Vary: Origin set even when Origin is not allowed
	req = httptest.NewRequest(http.MethodGet, "/badjson", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if !strings.Contains(strings.Join(rec.Header().Values("Vary"), ","), "Origin") {
		t.Fatalf("expected Vary: Origin for non-wildcard CORS, got %v", rec.Header())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unexpected ACAO for disallowed origin: %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}

	// 5. Recovery middleware re-panics http.ErrAbortHandler
	func() {
		defer func() {
			if r := recover(); r != http.ErrAbortHandler {
				t.Fatalf("expected http.ErrAbortHandler panic, got %v", r)
			}
		}()
		req = httptest.NewRequest(http.MethodGet, "/abort", nil)
		rec = httptest.NewRecorder()
		app.ServeHTTP(rec, req)
	}()

	// 6. SSE normalizes CRLF and CR
	req = httptest.NewRequest(http.MethodGet, "/sse-crlf", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	wantSSE := "event: msg\ndata: a\ndata: b\ndata: c\ndata: d\n\n"
	if rec.Body.String() != wantSSE {
		t.Fatalf("sse-crlf body = %q, want %q", rec.Body.String(), wantSSE)
	}

	// 7. Static uses os.OpenRoot and blocks symlink escaping dir
	rootDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "ok.txt"), []byte("public"), 0600); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(outsideFile, filepath.Join(rootDir, "escape.txt"))
	app.Static("/static", rootDir)

	req = httptest.NewRequest(http.MethodGet, "/static/ok.txt", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "public" {
		t.Fatalf("static ok.txt = (%d, %q)", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/static/escape.txt", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "top-secret") {
		t.Fatalf("static escape symlink leaked: (%d, %q)", rec.Code, rec.Body.String())
	}
}
