package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
