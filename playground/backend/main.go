package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

const (
	maxRunBodyBytes   = 1 << 20
	maxConcurrentRuns = 4
)

type runRequest struct {
	Code string `json:"code"`
}

type rateLimiter struct {
	mu      sync.Mutex
	clients map[string]time.Time
}

func newRateLimiter() *rateLimiter {
	rl := &rateLimiter{clients: make(map[string]time.Time)}
	// Evict stale entries every 5 minutes.
	go func() {
		for range time.Tick(5 * time.Minute) {
			rl.mu.Lock()
			for ip, last := range rl.clients {
				if time.Since(last) > time.Minute {
					delete(rl.clients, ip)
				}
			}
			rl.mu.Unlock()
		}
	}()
	return rl
}

func (rl *rateLimiter) allow(ip string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	last, ok := rl.clients[ip]
	if ok && time.Since(last) < 6*time.Second {
		return false
	}
	rl.clients[ip] = time.Now()
	return true
}

var (
	limiter = newRateLimiter()
	runSem  = make(chan struct{}, maxConcurrentRuns)
)

func handleRun(w http.ResponseWriter, r *http.Request) {
	origin := os.Getenv("CORS_ORIGIN")
	if origin == "" {
		origin = "https://odvcencio.github.io"
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

	if r.Method == "OPTIONS" {
		w.WriteHeader(204)
		return
	}
	if r.Method != "POST" {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		ip = host
	}
	if !limiter.allow(ip) {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRunBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}
	var req runRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}

	select {
	case runSem <- struct{}{}:
		defer func() { <-runSem }()
	default:
		http.Error(w, "sandbox busy, try again later", http.StatusServiceUnavailable)
		return
	}

	result, err := runSandbox(req.Code)
	if err != nil {
		http.Error(w, "sandbox: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func newServer(addr string) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/run", handleRun)
	return &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8081"
	}
	srv := newServer(":" + port)
	log.Printf("playground backend listening on :%s", port)
	log.Fatal(srv.ListenAndServe())
}
