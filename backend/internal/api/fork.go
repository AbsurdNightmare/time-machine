package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"backend/internal/model"
	"backend/internal/store"
)

type forkReq struct {
	FromStep         int    `json:"from_step"`
	Override         string `json:"override"`
	AllowSideEffects bool   `json:"allow_side_effects"`
	IdempotencyKey   string `json:"idempotency_key"`
}

type resumePayload struct {
	Event             string                `json:"event"`
	RunID             string                `json:"run_id"`
	ParentRunID       string                `json:"parent_run_id"`
	AgentVersion      string                `json:"agent_version,omitempty"`
	Mode              string                `json:"mode"`
	ForkFromStep      int                   `json:"fork_from_step"`
	RequestedFromStep int                   `json:"requested_from_step"`
	CheckpointStep    int                   `json:"checkpoint_step,omitempty"`
	ReplayFromStep    int                   `json:"replay_from_step,omitempty"`
	Override          string                `json:"override"`
	Checkpoint        json.RawMessage       `json:"checkpoint,omitempty"`
	CheckpointMeta    *model.CheckpointMeta `json:"checkpoint_meta,omitempty"`
	IngestURL         string                `json:"ingest_url"`
	StreamURL         string                `json:"stream_url"`
	ParentEventsURL   string                `json:"parent_events_url,omitempty"`
}

type forkInfoCheckpoint struct {
	StepID        int    `json:"step_id"`
	Forkable      bool   `json:"forkable"`
	SideEffects   string `json:"side_effects"`
	AgentVersion  string `json:"agent_version,omitempty"`
	SchemaVersion int    `json:"schema_version"`
	CreatedAt     int64  `json:"created_at"`
}

type forkInfoResponse struct {
	RunID                string              `json:"run_id"`
	Mode                 string              `json:"mode"`
	RequestedFromStep    int                 `json:"requested_from_step"`
	ForkFromStep         int                 `json:"fork_from_step"`
	Checkpoint           *forkInfoCheckpoint `json:"checkpoint,omitempty"`
	CanFork              bool                `json:"can_fork"`
	Reason               string              `json:"reason,omitempty"`
	Message              string              `json:"message,omitempty"`
	RequiresConfirmation bool                `json:"requires_confirmation"`
}

func (s *Server) handleFork(w http.ResponseWriter, r *http.Request) {
	parentID := r.PathValue("id")

	parent, err := s.store.GetRun(r.Context(), parentID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}

	var req forkReq
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if req.FromStep <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid_from_step", "from_step must be > 0")
		return
	}
	if len(req.Override) > 32*1024 {
		writeErr(w, http.StatusRequestEntityTooLarge, "override_too_large", "override must be <=32KB")
		return
	}
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	if len(req.IdempotencyKey) > 128 {
		writeErr(w, http.StatusBadRequest, "invalid_idempotency_key", "idempotency_key must be <=128 bytes")
		return
	}

	// fork 也可以安全重试：同一个 key + 同一父 run + 同一个请求步数返回已创建的子 run。
	if req.IdempotencyKey != "" {
		existing, err := s.store.GetRunByIdempotencyKey(r.Context(), req.IdempotencyKey)
		if err == nil {
			if existing.ParentRunID == parent.ID && existing.ForkRequestedStep == req.FromStep && existing.Override == req.Override {
				w.Header().Set("Idempotent-Replay", "true")
				writeJSON(w, http.StatusOK, existing)
				return
			}
			writeErr(w, http.StatusConflict, "idempotency_conflict",
				"idempotency_key was already used for a different fork request")
			return
		}
		if !errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
	}

	if parent.ResumeMode == model.ResumeNone || parent.ResumeURL == "" {
		writeErr(w, http.StatusConflict, "resume_not_supported",
			"this run's agent did not register a resume_url; fork cannot be executed")
		return
	}
	if !isTerminal(parent.Status) {
		writeErr(w, http.StatusConflict, "run_not_terminal",
			"fork is only allowed after the parent run reaches completed/failed/canceled")
		return
	}
	if !s.callbackAllowed(parent.ResumeURL) {
		writeErr(w, http.StatusConflict, "callback_not_allowed",
			"the parent run's resume_url is not allowed by the current callback policy")
		return
	}

	ok, err := s.store.HasStep(r.Context(), parent.ID, req.FromStep)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if !ok {
		writeErr(w, http.StatusBadRequest, "step_not_found", "from_step does not exist in this run")
		return
	}

	// resume 需要 <= from_step 的最近快照；绝不静默从第 1 步重跑。
	if parent.ResumeMode == model.ResumeResume {
		cp, err := s.store.GetLatestCheckpoint(r.Context(), parent.ID, req.FromStep)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusConflict, "checkpoint_not_found",
				"no checkpoint exists at or before from_step; resume fork rejected instead of silently restarting from step 1")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
		if !cp.Meta.Forkable {
			writeErr(w, http.StatusConflict, "checkpoint_not_forkable",
				"the latest checkpoint at or before from_step is marked forkable=false")
			return
		}
		if cp.Meta.SideEffects == model.SideEffectsIrreversible && !req.AllowSideEffects {
			writeErr(w, http.StatusConflict, "side_effects_require_confirmation",
				"the latest checkpoint declares irreversible side effects; retry with allow_side_effects=true after user confirmation")
			return
		}
	}
	if parent.ResumeMode == model.ResumeReplay && !req.AllowSideEffects {
		writeErr(w, http.StatusConflict, "side_effects_require_confirmation",
			"replay re-executes the selected step and may repeat external side effects; retry with allow_side_effects=true after user confirmation")
		return
	}

	child := &model.Run{
		ID:                model.NewRunID(),
		ParentRunID:       parent.ID,
		Kind:              model.KindFork,
		AgentVersion:      parent.AgentVersion,
		ForkRequestedStep: req.FromStep,
		AgentName:         parent.AgentName,
		Title:             parent.Title + " · fork",
		Input:             parent.Input,
		Status:            model.StatusRunning,
		Metadata:          parent.Metadata,
		Override:          req.Override,
		ResumeURL:         parent.ResumeURL,
		ResumeMode:        parent.ResumeMode,
		IdempotencyKey:    req.IdempotencyKey,
		CreatedAt:         model.NowMS(),
	}
	if len(child.Metadata) == 0 {
		child.Metadata = json.RawMessage(`{}`)
	}

	restored, err := s.store.ForkRun(r.Context(), parent.ID, req.FromStep, child, req.AllowSideEffects)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
		case errors.Is(err, store.ErrCheckpointNotFound):
			writeErr(w, http.StatusConflict, "checkpoint_not_found",
				"no checkpoint exists at or before from_step; resume fork rejected instead of silently restarting from step 1")
		case errors.Is(err, store.ErrCheckpointNotForkable):
			writeErr(w, http.StatusConflict, "checkpoint_not_forkable",
				"the latest checkpoint at or before from_step is marked forkable=false")
		case errors.Is(err, store.ErrSideEffectsNotAcknowledged):
			writeErr(w, http.StatusConflict, "side_effects_require_confirmation",
				"the latest checkpoint declares irreversible side effects; retry with allow_side_effects=true after user confirmation")
		case errors.Is(err, store.ErrIdempotencyConflict):
			existing, lookupErr := s.store.GetRunByIdempotencyKey(r.Context(), req.IdempotencyKey)
			if lookupErr == nil && existing.ParentRunID == parent.ID && existing.Override == req.Override {
				w.Header().Set("Idempotent-Replay", "true")
				writeJSON(w, http.StatusOK, existing)
				return
			}
			writeErr(w, http.StatusConflict, "idempotency_conflict",
				"idempotency_key was already used for a different fork request")
		default:
			writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		}
		return
	}

	// 立刻返回子 run，不等 Agent；前端可以马上跳到子 run 的实时页面。
	go s.resumeAgent(child, parent.ID, restored, req.Override)
	writeJSON(w, http.StatusCreated, child)
}

func (s *Server) handleForkInfo(w http.ResponseWriter, r *http.Request) {
	parentID := r.PathValue("id")
	fromStep, err := strconv.Atoi(r.URL.Query().Get("from_step"))
	if err != nil || fromStep <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid_from_step", "from_step query parameter must be a positive integer")
		return
	}
	parent, err := s.store.GetRun(r.Context(), parentID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}

	info := forkInfoResponse{
		RunID:             parent.ID,
		Mode:              parent.ResumeMode,
		RequestedFromStep: fromStep,
	}
	fail := func(reason, message string) {
		info.CanFork = false
		info.Reason = reason
		info.Message = message
		writeJSON(w, http.StatusOK, info)
	}

	if parent.ResumeMode == model.ResumeNone || parent.ResumeURL == "" {
		fail("resume_not_supported", "this run was not started with a resume_url")
		return
	}
	if !isTerminal(parent.Status) {
		fail("run_not_terminal", "wait for the parent run to finish before forking")
		return
	}
	if !s.callbackAllowed(parent.ResumeURL) {
		fail("callback_not_allowed", "the parent run's resume_url is blocked by the current callback policy")
		return
	}
	ok, err := s.store.HasStep(r.Context(), parent.ID, fromStep)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	if !ok {
		fail("step_not_found", "from_step does not exist in this run")
		return
	}

	info.ForkFromStep = fromStep
	info.CanFork = true
	if parent.ResumeMode == model.ResumeResume {
		cp, err := s.store.GetLatestCheckpoint(r.Context(), parent.ID, fromStep)
		if errors.Is(err, store.ErrNotFound) {
			info.ForkFromStep = 0
			fail("checkpoint_not_found",
				"no checkpoint exists at or before this step; fork would be rejected (no silent fallback to step 1)")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
			return
		}
		info.ForkFromStep = cp.StepID
		info.Checkpoint = &forkInfoCheckpoint{
			StepID:        cp.StepID,
			Forkable:      cp.Meta.Forkable,
			SideEffects:   cp.Meta.SideEffects,
			AgentVersion:  cp.Meta.AgentVersion,
			SchemaVersion: cp.Meta.SchemaVersion,
			CreatedAt:     cp.CreatedAt,
		}
		if !cp.Meta.Forkable {
			fail("checkpoint_not_forkable", "the checkpoint that would be restored is marked forkable=false")
			return
		}
		if cp.Meta.SideEffects == model.SideEffectsIrreversible {
			info.RequiresConfirmation = true
			info.Reason = "side_effects_require_confirmation"
			info.Message = "steps between the checkpoint and the selected step may have irreversible side effects; confirm before forking"
		}
	} else {
		// replay 没有 checkpoint 元数据可参考，但会重新执行所选步骤及之后逻辑，
		// 因此始终要求调用方显式确认可能的重复副作用。
		info.RequiresConfirmation = true
		info.Reason = "side_effects_require_confirmation"
		info.Message = "replay re-executes the selected step and may repeat external side effects; confirm before forking"
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) resumeAgent(child *model.Run, parentID string, checkpoint *model.Checkpoint, override string) {
	if !s.callbackAllowed(child.ResumeURL) {
		s.markRunFailed(child.ID, "resume_url is no longer allowed")
		return
	}

	base := strings.TrimRight(s.cfg.PublicBaseURL, "/")
	payload := resumePayload{
		Event:             "run.forked",
		RunID:             child.ID,
		ParentRunID:       parentID,
		AgentVersion:      child.AgentVersion,
		Mode:              child.ResumeMode,
		ForkFromStep:      child.ForkFromStep,
		RequestedFromStep: child.ForkRequestedStep,
		Override:          override,
		IngestURL:         base + "/api/v1/runs/" + child.ID + "/events",
		StreamURL:         base + "/api/v1/runs/" + child.ID + "/stream",
		ParentEventsURL:   base + "/api/v1/runs/" + parentID + "/events",
	}
	if checkpoint != nil {
		payload.CheckpointStep = checkpoint.StepID
		payload.Checkpoint = checkpoint.State
		meta := checkpoint.Meta
		payload.CheckpointMeta = &meta
	}
	if child.ResumeMode == model.ResumeReplay {
		payload.ReplayFromStep = child.ForkFromStep
	}
	body, err := json.Marshal(payload)
	if err != nil {
		s.markRunFailed(child.ID, "encode resume payload: "+err.Error())
		return
	}

	// 回调支持有限重试：Agent 用 X-TM-Idempotency-Key 对重复回调去重。
	const maxAttempts = 3
	var lastErr string
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if !s.callbackAllowed(child.ResumeURL) {
			s.markRunFailed(child.ID, "resume_url is no longer allowed")
			return
		}
		status, err := s.postCallback(child, body)
		if err == nil && status >= 200 && status < 300 {
			return
		}
		if err != nil {
			lastErr = err.Error()
		} else {
			lastErr = "HTTP " + strconv.Itoa(status)
		}
		retryable := err != nil || status == http.StatusRequestTimeout ||
			status == http.StatusTooEarly || status == http.StatusTooManyRequests || status >= 500
		if !retryable || attempt == maxAttempts {
			s.markRunFailed(child.ID, fmt.Sprintf("resume callback failed after %d attempt(s): %s", attempt, lastErr))
			return
		}
		time.Sleep(time.Duration(attempt) * 500 * time.Millisecond)
	}
}

func (s *Server) postCallback(child *model.Run, body []byte) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, child.ResumeURL, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	timestamp := time.Now().Unix()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-TM-Event", "run.forked")
	req.Header.Set("X-TM-Idempotency-Key", child.ID)
	req.Header.Set("X-TM-Timestamp", strconv.FormatInt(timestamp, 10))
	req.Header.Set("X-TM-Signature", signCallback(s.callbackSecret(), timestamp, body))
	req.Header.Set("User-Agent", "time-machine/0.2")

	client := &http.Client{
		Timeout: 15 * time.Second,
		// 不跟随重定向，降低 SSRF 风险。
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, nil
}

// markRunFailed 把"平台侧失败"也变成一条可视化事件，用户不用去翻服务端日志。
func (s *Server) markRunFailed(runID, message string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	run, err := s.store.GetRun(ctx, runID)
	if err != nil || isTerminal(run.Status) {
		return
	}

	// 先写错误事件并推送，再改状态：避免 SSE 的轮询恰好看到 failed 后提前收尾，
	// 导致前端错过了这条说明失败原因的 error 事件。
	saved, err := s.store.AppendEvents(ctx, runID, []model.Event{{
		NodeName:  "Platform",
		EventType: "error",
		Content:   message,
		Status:    "error",
	}})
	if err == nil {
		for _, e := range saved {
			s.hub.Publish(runID, e)
		}
	}

	now := model.NowMS()
	_, _ = s.store.TransitionRunStatus(ctx, runID, model.StatusRunning, model.StatusFailed, &now)
}
