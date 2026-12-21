package api

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"backend/internal/config"
	"backend/internal/hub"
	"backend/internal/store"
)

type Server struct {
	cfg     config.Config
	store   store.Store
	hub     *hub.Hub
	mux     *http.ServeMux
	handler http.Handler
	limiter *limiterStore
}

func New(cfg config.Config, st store.Store, h *hub.Hub) *Server {
	s := &Server{cfg: cfg, store: st, hub: h, mux: http.NewServeMux()}
	s.limiter = newDefaultLimiter()
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			s.limiter.sweep(time.Hour)
		}
	}()
	s.routes()
	s.handler = s.withCORS(s.rateLimit(s.mux))
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// ---- Agent 写入（需要 API Key）----
	s.mux.HandleFunc("POST /api/v1/runs", s.requireKey(s.handleCreateRun))
	s.mux.HandleFunc("POST /api/v1/runs/{id}/events", s.requireKey(s.handleAppendEvents))
	s.mux.HandleFunc("POST /api/v1/runs/{id}/checkpoint", s.requireKey(s.handleCheckpoint))
	s.mux.HandleFunc("POST /api/v1/runs/{id}/finish", s.requireKey(s.handleFinish))
	s.mux.HandleFunc("POST /api/v1/runs/{id}/fork", s.requireKey(s.handleFork))

	// ---- Web / SDK 读取（MVP 公开，靠不可猜的 run_id）----
	// 设置 TM_READ_KEY 后，读接口必须携带 Read Key（或 API Key）。
	s.mux.HandleFunc("GET /api/v1/runs", s.requireRead(s.handleListRuns))
	s.mux.HandleFunc("GET /api/v1/runs/{id}", s.requireRead(s.handleGetRun))
	s.mux.HandleFunc("GET /api/v1/runs/{id}/events", s.requireRead(s.handleListEvents))
	s.mux.HandleFunc("GET /api/v1/runs/{id}/stream", s.requireRead(s.handleStream))
	s.mux.HandleFunc("GET /api/v1/runs/{id}/fork-info", s.requireRead(s.handleForkInfo))

	if s.cfg.EnableDemo {
		// demo 会写库并消耗资源，同样必须使用 API Key。
		s.mux.HandleFunc("POST /api/v1/demo/runs", s.requireKey(s.handleDemoRun))
	}
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		for _, allowed := range s.cfg.AllowOrigins {
			if origin != "" && (allowed == "*" || allowed == origin) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Add("Vary", "Origin")
				break
			}
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) rateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.limiter.allow(clientIP(r)) {
			writeErr(w, http.StatusTooManyRequests, "rate_limited", "too many requests")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !constantTimeEqual(bearerToken(r), s.cfg.APIKey) {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "missing or invalid API key")
			return
		}
		next(w, r)
	}
}

// requireRead 在配置了 TM_READ_KEY 时保护所有读接口。
// 未配置时保持本地开发的公开读；生产部署应设置 Read Key 并通过 BFF 隐藏它。
func (s *Server) requireRead(next http.HandlerFunc) http.HandlerFunc {
	if s.cfg.ReadKey == "" {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		got := bearerToken(r)
		if !constantTimeEqual(got, s.cfg.ReadKey) && !constantTimeEqual(got, s.cfg.APIKey) {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "missing or invalid read key")
			return
		}
		next(w, r)
	}
}

func bearerToken(r *http.Request) string {
	return strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
}

func constantTimeEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}
