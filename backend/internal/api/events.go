package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"backend/internal/model"
	"backend/internal/store"
)

type appendEventsReq struct {
	Events []model.Event `json:"events"`
}

func (s *Server) handleAppendEvents(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)

	var req appendEventsReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if len(req.Events) == 0 || len(req.Events) > 100 {
		writeErr(w, http.StatusBadRequest, "invalid_batch", "events must contain 1..100 items")
		return
	}

	for i := range req.Events {
		e := &req.Events[i]
		if e.NodeName == "" || e.EventType == "" {
			writeErr(w, http.StatusBadRequest, "invalid_event",
				"node_name and event_type are required for every event")
			return
		}
		if len(e.Content) > 64*1024 || len(e.Payload) > 256*1024 {
			writeErr(w, http.StatusRequestEntityTooLarge, "event_too_large",
				"content must be <=64KB and payload <=256KB")
			return
		}
		if len(e.ClientEventID) > 128 {
			writeErr(w, http.StatusBadRequest, "invalid_event",
				"client_event_id must be <=128 bytes")
			return
		}
		// 这些字段只能由服务端分配，忽略客户端伪造值。
		e.ID = 0
		e.Seq = 0
		e.RunID = ""
	}

	saved, err := s.store.AppendEvents(r.Context(), runID, req.Events)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
		return
	}
	if errors.Is(err, store.ErrRunFinished) {
		writeErr(w, http.StatusConflict, "run_finished",
			"run is already finished; late events are rejected (retry an already-stored event with its client_event_id is allowed)")
		return
	}
	if errors.Is(err, store.ErrStepOutOfOrder) {
		writeErr(w, http.StatusBadRequest, "step_out_of_order",
			"step_id must not decrease within a run; keep steps monotonic and batch retries use client_event_id")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}

	// 先落状态再发布：保证前端收到 finish 后重新拉 run 时状态已经是 completed。
	finished := false
	for _, e := range saved {
		if e.EventType == "finish" {
			finished = true
			break
		}
	}
	if finished {
		now := model.NowMS()
		_, _ = s.store.TransitionRunStatus(r.Context(), runID, model.StatusRunning, model.StatusCompleted, &now)
	}
	for _, e := range saved {
		s.hub.Publish(runID, e)
	}

	next := int64(1)
	for _, e := range saved {
		if e.Seq+1 > next {
			next = e.Seq + 1
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"events":   saved,
		"next_seq": next,
	})
}

func (s *Server) handleListEvents(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after_seq"), 10, 64)
	runID := r.PathValue("id")
	if _, err := s.store.GetRun(r.Context(), runID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	events, err := s.store.ListEvents(r.Context(), runID, after)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) handleFinish(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Status string `json:"status"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req)

	status := req.Status
	if status == "" {
		status = model.StatusCompleted
	}
	switch status {
	case model.StatusCompleted, model.StatusFailed, model.StatusCanceled:
	default:
		writeErr(w, http.StatusBadRequest, "invalid_status",
			"status must be completed, failed or canceled")
		return
	}

	now := model.NowMS()
	runID := r.PathValue("id")
	current, err := s.store.GetRun(r.Context(), runID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if isTerminal(current.Status) {
		if current.Status == status {
			// finish 是幂等操作：例如 finish 事件已把 run 置为 completed，
			// 或响应丢失后的客户端重试，都直接返回成功。
			writeJSON(w, http.StatusOK, map[string]any{"status": status, "idempotent": true})
			return
		}
		writeErr(w, http.StatusConflict, "run_finished", "run is already "+current.Status)
		return
	}
	changed, err := s.store.TransitionRunStatus(r.Context(), runID, model.StatusRunning, status, &now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if !changed {
		writeErr(w, http.StatusConflict, "run_finished", "run is no longer running")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": status})
}

func (s *Server) handleCheckpoint(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StepID        int             `json:"step_id"`
		State         json.RawMessage `json:"state"`
		Forkable      *bool           `json:"forkable"`
		SideEffects   string          `json:"side_effects"`
		AgentVersion  string          `json:"agent_version"`
		SchemaVersion int             `json:"schema_version"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 300<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if req.StepID <= 0 || len(req.State) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_checkpoint",
			"step_id (>0) and state are required")
		return
	}
	runID := r.PathValue("id")
	run, err := s.store.GetRun(r.Context(), runID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if isTerminal(run.Status) {
		writeErr(w, http.StatusConflict, "run_finished", "run is already "+run.Status+"; checkpoints are rejected")
		return
	}
	meta, err := checkpointMetaFromRequest(req.Forkable, req.SideEffects, req.AgentVersion, req.SchemaVersion, run)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_checkpoint_meta", err.Error())
		return
	}
	if err := s.store.SaveCheckpoint(r.Context(), runID, req.StepID, req.State, meta); err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"checkpoint": map[string]any{
			"step_id":        req.StepID,
			"forkable":       meta.Forkable,
			"side_effects":   meta.SideEffects,
			"agent_version":  meta.AgentVersion,
			"schema_version": meta.SchemaVersion,
		},
	})
}

func checkpointMetaFromRequest(forkable *bool, sideEffects, agentVersion string, schemaVersion int, run *model.Run) (model.CheckpointMeta, error) {
	meta := model.CheckpointMeta{
		Forkable:      true,
		SideEffects:   model.SideEffectsNone,
		AgentVersion:  run.AgentVersion,
		SchemaVersion: model.CheckpointSchemaVersion,
	}
	if forkable != nil {
		meta.Forkable = *forkable
	}
	if sideEffects != "" {
		switch sideEffects {
		case model.SideEffectsNone, model.SideEffectsIdempotent, model.SideEffectsIrreversible:
			meta.SideEffects = sideEffects
		default:
			return meta, fmt.Errorf(`side_effects must be "none", "idempotent" or "irreversible"`)
		}
	}
	agentVersion = strings.TrimSpace(agentVersion)
	if len(agentVersion) > 128 {
		return meta, errors.New("agent_version must be <=128 bytes")
	}
	if agentVersion != "" {
		meta.AgentVersion = agentVersion
	}
	if schemaVersion != 0 {
		if schemaVersion < 1 {
			return meta, errors.New("schema_version must be >=1")
		}
		meta.SchemaVersion = schemaVersion
	}
	return meta, nil
}
