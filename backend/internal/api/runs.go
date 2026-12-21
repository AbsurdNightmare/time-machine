package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"backend/internal/model"
	"backend/internal/store"
)

type createRunReq struct {
	AgentName      string          `json:"agent_name"`
	Title          string          `json:"title"`
	Input          string          `json:"input"`
	Metadata       json.RawMessage `json:"metadata"`
	ResumeURL      string          `json:"resume_url"`
	ResumeMode     string          `json:"resume_mode"`
	Kind           string          `json:"kind"`
	ParentRunID    string          `json:"parent_run_id"`
	AgentVersion   string          `json:"agent_version"`
	IdempotencyKey string          `json:"idempotency_key"`
}

func (s *Server) handleCreateRun(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req createRunReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}

	req.AgentName = strings.TrimSpace(req.AgentName)
	if req.AgentName == "" {
		writeErr(w, http.StatusBadRequest, "agent_name_required", "agent_name is required")
		return
	}
	req.Kind = strings.TrimSpace(req.Kind)
	req.ParentRunID = strings.TrimSpace(req.ParentRunID)
	req.AgentVersion = strings.TrimSpace(req.AgentVersion)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	if len(req.AgentVersion) > 128 {
		writeErr(w, http.StatusBadRequest, "invalid_agent_version", "agent_version must be <=128 bytes")
		return
	}
	if len(req.IdempotencyKey) > 128 {
		writeErr(w, http.StatusBadRequest, "invalid_idempotency_key", "idempotency_key must be <=128 bytes")
		return
	}
	if req.Kind == "" {
		if req.ParentRunID != "" {
			req.Kind = model.KindSubagent
		} else {
			req.Kind = model.KindRoot
		}
	}
	switch req.Kind {
	case model.KindRoot:
		if req.ParentRunID != "" {
			writeErr(w, http.StatusBadRequest, "invalid_parent", "root runs cannot have parent_run_id")
			return
		}
	case model.KindSubagent:
		if req.ParentRunID == "" {
			writeErr(w, http.StatusBadRequest, "parent_run_id_required", "subagent runs require parent_run_id")
			return
		}
		if _, err := s.store.GetRun(r.Context(), req.ParentRunID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "parent_run_not_found", "parent run not found")
				return
			}
			writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
	default:
		writeErr(w, http.StatusBadRequest, "invalid_kind",
			`kind must be "root" or "subagent"; "fork" is assigned by the platform`)
		return
	}
	if req.ResumeMode == "" {
		req.ResumeMode = model.ResumeNone
	}
	switch req.ResumeMode {
	case model.ResumeNone, model.ResumeReplay, model.ResumeResume:
	default:
		writeErr(w, http.StatusBadRequest, "invalid_resume_mode",
			`resume_mode must be "none", "replay" or "resume"`)
		return
	}
	if req.ResumeMode != model.ResumeNone {
		if req.ResumeURL == "" || !validHTTPURL(req.ResumeURL) {
			writeErr(w, http.StatusBadRequest, "invalid_resume_url",
				"resume_url must be an absolute http(s) URL when resume_mode is enabled")
			return
		}
		if !s.callbackAllowed(req.ResumeURL) {
			writeErr(w, http.StatusBadRequest, "resume_url_not_allowed",
				"resume_url host is not allowed; use HTTPS in production, or set TM_ALLOW_PRIVATE_CALLBACKS=1 for local development")
			return
		}
	}
	if len(req.Metadata) == 0 {
		req.Metadata = json.RawMessage(`{}`)
	}
	if len(req.Metadata) > 64*1024 {
		writeErr(w, http.StatusRequestEntityTooLarge, "metadata_too_large", "metadata must be <=64KB")
		return
	}

	// 创建 run 也支持幂等重试：重复的 idempotency_key 返回第一次创建的 run。
	if req.IdempotencyKey != "" {
		existing, err := s.store.GetRunByIdempotencyKey(r.Context(), req.IdempotencyKey)
		if err == nil {
			w.Header().Set("Idempotent-Replay", "true")
			writeJSON(w, http.StatusOK, existing)
			return
		}
		if !errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
	}

	run := &model.Run{
		ID:             model.NewRunID(),
		Kind:           req.Kind,
		ParentRunID:    req.ParentRunID,
		AgentVersion:   req.AgentVersion,
		AgentName:      req.AgentName,
		Title:          strings.TrimSpace(req.Title),
		Input:          req.Input,
		Status:         model.StatusRunning,
		Metadata:       req.Metadata,
		ResumeURL:      req.ResumeURL,
		ResumeMode:     req.ResumeMode,
		IdempotencyKey: req.IdempotencyKey,
		CreatedAt:      model.NowMS(),
	}
	if run.Title == "" {
		run.Title = run.AgentName
	}
	if err := s.store.CreateRun(r.Context(), run); err != nil {
		if errors.Is(err, store.ErrIdempotencyConflict) {
			existing, lookupErr := s.store.GetRunByIdempotencyKey(r.Context(), req.IdempotencyKey)
			if lookupErr == nil {
				w.Header().Set("Idempotent-Replay", "true")
				writeJSON(w, http.StatusOK, existing)
				return
			}
		}
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, run)
}

func validHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := s.store.ListRuns(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.store.GetRun(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, run)
}
