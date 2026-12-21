package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"backend/internal/config"
	"backend/internal/hub"
	"backend/internal/model"
	"backend/internal/store"
)

const (
	testAPIKey      = "api-key"
	testReadKey     = "read-key"
	testCallbackKey = "callback-secret"
)

type testEnv struct {
	t   *testing.T
	ts  *httptest.Server
	st  *store.SQLite
	cfg config.Config
	srv *Server
	hub *hub.Hub
}

func newTestEnv(t *testing.T, mutate func(*config.Config)) *testEnv {
	t.Helper()
	cfg := config.Config{
		Addr:                  ":0",
		DBPath:                filepath.Join(t.TempDir(), "api.db"),
		APIKey:                testAPIKey,
		ReadKey:               testReadKey,
		CallbackSecret:        testCallbackKey,
		PublicBaseURL:         "http://platform.test",
		AllowOrigins:          []string{"http://localhost:3100"},
		EnableDemo:            true,
		AllowPrivateCallbacks: true,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	st, err := store.OpenSQLite(cfg.DBPath, cfg.EncryptionKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := hub.New()
	srv := New(cfg, st, h)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return &testEnv{t: t, ts: ts, st: st, cfg: cfg, srv: srv, hub: h}
}

func (e *testEnv) do(method, path, token string, body any) (int, http.Header, []byte) {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.ts.URL+path, reader)
	if err != nil {
		e.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Clone(), raw
}

func (e *testEnv) read(path string) (int, []byte) {
	e.t.Helper()
	status, _, raw := e.do(http.MethodGet, path, testReadKey, nil)
	return status, raw
}

func decode[S any](t *testing.T, raw []byte) S {
	t.Helper()
	var v S
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode response: %v; body=%s", err, raw)
	}
	return v
}

type errEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func wantStatus(t *testing.T, got, want int, raw []byte) {
	t.Helper()
	if got != want {
		t.Fatalf("status=%d want %d body=%s", got, want, raw)
	}
}

func wantErrCode(t *testing.T, status int, raw []byte, statusWanted int, wantCode string) {
	t.Helper()
	wantStatus(t, status, statusWanted, raw)
	e := decode[errEnvelope](t, raw)
	if e.Error.Code != wantCode {
		t.Fatalf("error code=%q want %q body=%s", e.Error.Code, wantCode, raw)
	}
}

func (e *testEnv) createRun(body map[string]any, want int) model.Run {
	e.t.Helper()
	status, headers, raw := e.do(http.MethodPost, "/api/v1/runs", testAPIKey, body)
	if status != want {
		e.t.Fatalf("create run status=%d want %d body=%s", status, want, raw)
	}
	if want == http.StatusCreated {
		if headers.Get("Idempotent-Replay") != "" {
			e.t.Fatalf("first create should not be marked Idempotent-Replay")
		}
	} else if headers.Get("Idempotent-Replay") != "true" {
		e.t.Fatalf("idempotent create should return Idempotent-Replay=true, got %q", headers.Get("Idempotent-Replay"))
	}
	return decode[model.Run](e.t, raw)
}

func (e *testEnv) appendEvents(runID string, events []model.Event, want int) []model.Event {
	e.t.Helper()
	status, _, raw := e.do(http.MethodPost, "/api/v1/runs/"+runID+"/events", testAPIKey,
		map[string]any{"events": events})
	if status != want {
		e.t.Fatalf("append events status=%d want %d body=%s", status, want, raw)
	}
	if want != http.StatusCreated {
		return nil
	}
	resp := decode[struct {
		Events []model.Event `json:"events"`
	}](e.t, raw)
	return resp.Events
}

func (e *testEnv) finish(runID, status string) {
	e.t.Helper()
	code, _, raw := e.do(http.MethodPost, "/api/v1/runs/"+runID+"/finish", testAPIKey,
		map[string]any{"status": status})
	if code != http.StatusOK {
		e.t.Fatalf("finish status=%d body=%s", code, raw)
	}
}

func (e *testEnv) fork(runID string, body map[string]any, want int) (http.Header, []byte) {
	e.t.Helper()
	status, headers, raw := e.do(http.MethodPost, "/api/v1/runs/"+runID+"/fork", testAPIKey, body)
	if status != want {
		e.t.Fatalf("fork status=%d want %d body=%s", status, want, raw)
	}
	return headers, raw
}

func (e *testEnv) listRuns() []model.Run {
	e.t.Helper()
	status, raw := e.read("/api/v1/runs")
	wantStatus(e.t, status, http.StatusOK, raw)
	return decode[struct {
		Runs []model.Run `json:"runs"`
	}](e.t, raw).Runs
}

type callbackCapture struct {
	Size           int
	SignatureValid bool
	Signature      string
	Timestamp      int64
	IdempotencyKey string
	Event          string
	RawBody        []byte
	Payload        map[string]any
}

type fakeAgent struct {
	server   *httptest.Server
	status   int
	mu       sync.Mutex
	captures []callbackCapture
}

func newFakeAgent(t *testing.T, secret string, status int) *fakeAgent {
	fa := &fakeAgent{status: status}
	fa.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		ts, _ := strconv.ParseInt(r.Header.Get("X-TM-Timestamp"), 10, 64)
		cap := callbackCapture{
			Size:           len(body),
			Signature:      r.Header.Get("X-TM-Signature"),
			Timestamp:      ts,
			SignatureValid: r.Header.Get("X-TM-Signature") == signCallback(secret, ts, body),
			IdempotencyKey: r.Header.Get("X-TM-Idempotency-Key"),
			Event:          r.Header.Get("X-TM-Event"),
			RawBody:        body,
		}
		_ = json.Unmarshal(body, &cap.Payload)
		fa.mu.Lock()
		fa.captures = append(fa.captures, cap)
		fa.mu.Unlock()
		if !cap.SignatureValid {
			http.Error(w, "bad signature", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(fa.status)
	}))
	t.Cleanup(fa.server.Close)
	return fa
}

func (fa *fakeAgent) count() int {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	return len(fa.captures)
}

func (fa *fakeAgent) list() []callbackCapture {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	out := make([]callbackCapture, len(fa.captures))
	copy(out, fa.captures)
	return out
}

func (fa *fakeAgent) waitCount(t *testing.T, wantAtLeast int) []callbackCapture {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if fa.count() >= wantAtLeast {
			return fa.list()
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d callbacks, got %d", wantAtLeast, fa.count())
	return nil
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestReadAuth(t *testing.T) {
	e := newTestEnv(t, nil)

	status, _, raw := e.do(http.MethodGet, "/healthz", "", nil)
	wantStatus(t, status, http.StatusOK, raw)

	status, _, raw = e.do(http.MethodGet, "/api/v1/runs", "", nil)
	wantStatus(t, status, http.StatusUnauthorized, raw)

	status, _, raw = e.do(http.MethodGet, "/api/v1/runs", "wrong-key", nil)
	wantStatus(t, status, http.StatusUnauthorized, raw)
	wantErrCode(t, status, raw, http.StatusUnauthorized, "unauthorized")

	status, raw = e.read("/api/v1/runs")
	wantStatus(t, status, http.StatusOK, raw)

	// API Key 也可以访问读接口，方便 Agent 读取父 run 的事件。
	status, _, raw = e.do(http.MethodGet, "/api/v1/runs", testAPIKey, nil)
	wantStatus(t, status, http.StatusOK, raw)

	// demo 接口是写操作，必须带 API Key。
	status, _, raw = e.do(http.MethodPost, "/api/v1/demo/runs", "", map[string]any{"query": "x"})
	wantStatus(t, status, http.StatusUnauthorized, raw)
}

func TestCreateRunValidationAndIdempotency(t *testing.T) {
	e := newTestEnv(t, nil)
	agent := newFakeAgent(t, testCallbackKey, http.StatusOK)

	root := e.createRun(map[string]any{
		"agent_name":      "test-agent",
		"title":           "root run",
		"input":           "hello",
		"agent_version":   "v1",
		"idempotency_key": "create-run-1",
	}, http.StatusCreated)
	if root.Kind != model.KindRoot || root.AgentVersion != "v1" {
		t.Fatalf("unexpected root: %+v", root)
	}
	again := e.createRun(map[string]any{
		"agent_name":      "ignored",
		"idempotency_key": "create-run-1",
	}, http.StatusOK)
	if again.ID != root.ID {
		t.Fatalf("idempotent create returned different run: %s vs %s", again.ID, root.ID)
	}

	sub := e.createRun(map[string]any{
		"agent_name":    "helper",
		"parent_run_id": root.ID,
		"kind":          model.KindSubagent,
	}, http.StatusCreated)
	if sub.Kind != model.KindSubagent || sub.ParentRunID != root.ID {
		t.Fatalf("unexpected subagent: %+v", sub)
	}

	status, _, raw := e.do(http.MethodPost, "/api/v1/runs", testAPIKey, map[string]any{
		"agent_name": "x", "parent_run_id": root.ID, "kind": model.KindRoot,
	})
	wantErrCode(t, status, raw, http.StatusBadRequest, "invalid_parent")

	status, _, raw = e.do(http.MethodPost, "/api/v1/runs", testAPIKey, map[string]any{
		"agent_name": "x", "kind": model.KindFork,
	})
	wantErrCode(t, status, raw, http.StatusBadRequest, "invalid_kind")

	status, _, raw = e.do(http.MethodPost, "/api/v1/runs", testAPIKey, map[string]any{
		"agent_name": "x", "kind": model.KindSubagent,
	})
	wantErrCode(t, status, raw, http.StatusBadRequest, "parent_run_id_required")

	status, _, raw = e.do(http.MethodPost, "/api/v1/runs", testAPIKey, map[string]any{"agent_name": ""})
	wantErrCode(t, status, raw, http.StatusBadRequest, "agent_name_required")

	status, _, raw = e.do(http.MethodPost, "/api/v1/runs", testAPIKey, map[string]any{
		"agent_name": "x", "resume_mode": "bogus",
	})
	wantErrCode(t, status, raw, http.StatusBadRequest, "invalid_resume_mode")

	status, _, raw = e.do(http.MethodPost, "/api/v1/runs", testAPIKey, map[string]any{
		"agent_name": "x", "resume_mode": model.ResumeResume,
	})
	wantErrCode(t, status, raw, http.StatusBadRequest, "invalid_resume_url")

	// resume_url 是服务端机密，不能出现在读响应里。
	status, _, raw = e.do(http.MethodPost, "/api/v1/runs", testAPIKey, map[string]any{
		"agent_name": "resumable", "resume_mode": model.ResumeResume, "resume_url": agent.server.URL,
	})
	wantStatus(t, status, http.StatusCreated, raw)
	if strings.Contains(string(raw), "resume_url") || strings.Contains(string(raw), agent.server.URL) {
		t.Fatalf("resume_url leaked in response: %s", raw)
	}
	created := decode[model.Run](t, raw)
	if created.ResumeURL != "" {
		t.Fatalf("response model should not carry resume_url")
	}
}

func TestForkRejectsMissingCheckpointAndReplayWorks(t *testing.T) {
	e := newTestEnv(t, nil)
	agent := newFakeAgent(t, testCallbackKey, http.StatusOK)

	// 1) resume 模式：没有 checkpoint 时 fork 必须失败，绝不静默从第 1 步重跑。
	parent := e.createRun(map[string]any{
		"agent_name":    "resumable",
		"title":         "parent",
		"resume_mode":   model.ResumeResume,
		"resume_url":    agent.server.URL,
		"agent_version": "v1",
	}, http.StatusCreated)
	e.appendEvents(parent.ID, []model.Event{
		{NodeName: "Input", EventType: "start", StepID: 1, Content: "one"},
		{NodeName: "LLM", EventType: "thought", StepID: 2, Content: "two"},
	}, http.StatusCreated)

	_, raw := e.fork(parent.ID, map[string]any{"from_step": 2, "override": "retry"}, http.StatusConflict)
	wantErrCode(t, http.StatusConflict, raw, http.StatusConflict, "run_not_terminal")

	e.finish(parent.ID, model.StatusCompleted)

	_, raw = e.fork(parent.ID, map[string]any{"from_step": 2, "override": "retry"}, http.StatusConflict)
	wantErrCode(t, http.StatusConflict, raw, http.StatusConflict, "checkpoint_not_found")
	if agent.count() != 0 {
		t.Fatalf("rejected fork must not call the agent, got %d callbacks", agent.count())
	}
	status, raw := e.read("/api/v1/runs/" + parent.ID + "/fork-info?from_step=2")
	wantStatus(t, status, http.StatusOK, raw)
	info := decode[forkInfoResponse](t, raw)
	if info.CanFork || info.Reason != "checkpoint_not_found" || info.ForkFromStep != 0 {
		t.Fatalf("unexpected fork-info for missing checkpoint: %+v", info)
	}
	if runs := e.listRuns(); len(runs) != 1 {
		t.Fatalf("rejected fork must not create a child, got %d runs", len(runs))
	}

	// 2) replay 模式：没有 checkpoint 也可以 fork，前缀事件来自录制轨迹，Agent 不收到 checkpoint。
	replayParent := e.createRun(map[string]any{
		"agent_name":  "replayer",
		"resume_mode": model.ResumeReplay,
		"resume_url":  agent.server.URL,
	}, http.StatusCreated)
	e.appendEvents(replayParent.ID, []model.Event{
		{NodeName: "Input", EventType: "start", StepID: 1, Content: "one"},
		{NodeName: "LLM", EventType: "thought", StepID: 2, Content: "two"},
	}, http.StatusCreated)
	e.finish(replayParent.ID, model.StatusCompleted)

	status, raw = e.read("/api/v1/runs/" + replayParent.ID + "/fork-info?from_step=2")
	wantStatus(t, status, http.StatusOK, raw)
	replayInfo := decode[forkInfoResponse](t, raw)
	if !replayInfo.CanFork || !replayInfo.RequiresConfirmation ||
		replayInfo.Reason != "side_effects_require_confirmation" || replayInfo.Checkpoint != nil {
		t.Fatalf("replay fork-info must require side-effect confirmation: %+v", replayInfo)
	}

	// replay 会重新执行所选步骤及之后逻辑，也必须有显式确认。
	_, raw = e.fork(replayParent.ID, map[string]any{
		"from_step": 2, "override": "different branch", "idempotency_key": "replay-fork-1",
	}, http.StatusConflict)
	wantErrCode(t, http.StatusConflict, raw, http.StatusConflict, "side_effects_require_confirmation")
	if agent.count() != 0 {
		t.Fatalf("rejected replay fork must not call the agent, got %d callbacks", agent.count())
	}

	headers, raw := e.fork(replayParent.ID, map[string]any{
		"from_step": 2, "override": "different branch", "idempotency_key": "replay-fork-1",
		"allow_side_effects": true,
	}, http.StatusCreated)
	if headers.Get("Idempotent-Replay") != "" {
		t.Fatalf("new replay fork should not be marked idempotent replay")
	}
	child := decode[model.Run](t, raw)
	if child.Kind != model.KindFork || child.CheckpointStep != 0 || child.ForkFromStep != 2 || child.ForkRequestedStep != 2 {
		t.Fatalf("unexpected replay child: %+v", child)
	}
	caps := agent.waitCount(t, 1)
	cap := caps[len(caps)-1]
	if !cap.SignatureValid {
		t.Fatalf("callback signature invalid")
	}
	if cap.IdempotencyKey != child.ID || cap.Event != "run.forked" {
		t.Fatalf("unexpected callback headers: idem=%q event=%q", cap.IdempotencyKey, cap.Event)
	}
	payload := cap.Payload
	if payload["mode"] != model.ResumeReplay || int(payload["fork_from_step"].(float64)) != 2 ||
		int(payload["replay_from_step"].(float64)) != 2 || payload["checkpoint"] != nil {
		t.Fatalf("unexpected replay callback payload: %s", cap.RawBody)
	}
	if payload["ingest_url"] != "http://platform.test/api/v1/runs/"+child.ID+"/events" ||
		payload["parent_events_url"] != "http://platform.test/api/v1/runs/"+replayParent.ID+"/events" {
		t.Fatalf("callback URLs wrong: %s", cap.RawBody)
	}

	// 子 run 只复制 step_id < 2 的前缀，并重排 seq。
	status, raw = e.read("/api/v1/runs/" + child.ID + "/events")
	wantStatus(t, status, http.StatusOK, raw)
	events := decode[struct {
		Events []model.Event `json:"events"`
	}](t, raw).Events
	if len(events) != 1 || events[0].StepID != 1 || events[0].Seq != 1 {
		t.Fatalf("replay child prefix wrong: %+v", events)
	}

	// 幂等重试返回同一个子 run，且不重复回调。
	headers, raw = e.fork(replayParent.ID, map[string]any{
		"from_step": 2, "override": "different branch", "idempotency_key": "replay-fork-1",
		"allow_side_effects": true,
	}, http.StatusOK)
	if headers.Get("Idempotent-Replay") != "true" {
		t.Fatalf("idempotent fork retry should set Idempotent-Replay")
	}
	if again := decode[model.Run](t, raw); again.ID != child.ID {
		t.Fatalf("idempotent fork retry returned different child")
	}
	time.Sleep(200 * time.Millisecond)
	if agent.count() != 1 {
		t.Fatalf("idempotent fork retry must not trigger another callback, got %d", agent.count())
	}
}

func TestResumeForkCheckpointContract(t *testing.T) {
	e := newTestEnv(t, nil)
	agent := newFakeAgent(t, testCallbackKey, http.StatusOK)

	parent := e.createRun(map[string]any{
		"agent_name":    "resumable",
		"title":         "parent",
		"resume_mode":   model.ResumeResume,
		"resume_url":    agent.server.URL,
		"agent_version": "v2",
	}, http.StatusCreated)
	e.appendEvents(parent.ID, []model.Event{
		{NodeName: "Input", EventType: "start", StepID: 1, Content: "one"},
		{NodeName: "LLM", EventType: "thought", StepID: 2, Content: "two"},
		{NodeName: "Tool", EventType: "action", StepID: 3, Content: "three"},
	}, http.StatusCreated)

	for _, cp := range []map[string]any{
		{"step_id": 2, "state": map[string]any{"at": 2}, "forkable": false},
		{"step_id": 3, "state": map[string]any{"at": 3}, "side_effects": model.SideEffectsIrreversible},
	} {
		status, _, raw := e.do(http.MethodPost, "/api/v1/runs/"+parent.ID+"/checkpoint", testAPIKey, cp)
		wantStatus(t, status, http.StatusOK, raw)
	}
	e.finish(parent.ID, model.StatusCompleted)

	_, raw := e.fork(parent.ID, map[string]any{"from_step": 2}, http.StatusConflict)
	wantErrCode(t, http.StatusConflict, raw, http.StatusConflict, "checkpoint_not_forkable")

	_, raw = e.fork(parent.ID, map[string]any{"from_step": 3}, http.StatusConflict)
	wantErrCode(t, http.StatusConflict, raw, http.StatusConflict, "side_effects_require_confirmation")

	status, raw := e.read("/api/v1/runs/" + parent.ID + "/fork-info?from_step=3")
	wantStatus(t, status, http.StatusOK, raw)
	info := decode[forkInfoResponse](t, raw)
	if !info.CanFork || !info.RequiresConfirmation || info.ForkFromStep != 3 || info.Checkpoint == nil ||
		info.Checkpoint.StepID != 3 || info.Checkpoint.SideEffects != model.SideEffectsIrreversible {
		t.Fatalf("unexpected fork-info: %+v", info)
	}

	_, raw = e.fork(parent.ID, map[string]any{
		"from_step": 3, "allow_side_effects": true, "override": "重新执行第 3 步", "idempotency_key": "resume-fork-1",
	}, http.StatusCreated)
	child := decode[model.Run](t, raw)
	if child.Kind != model.KindFork || child.CheckpointStep != 3 || child.ForkFromStep != 3 ||
		child.ForkRequestedStep != 3 || child.AgentVersion != "v2" || child.Override != "重新执行第 3 步" {
		t.Fatalf("unexpected resume child: %+v", child)
	}

	caps := agent.waitCount(t, 1)
	cap := caps[len(caps)-1]
	if !cap.SignatureValid {
		t.Fatalf("callback signature invalid")
	}
	p := cap.Payload
	if p["mode"] != model.ResumeResume || p["run_id"] != child.ID || p["parent_run_id"] != parent.ID ||
		int(p["fork_from_step"].(float64)) != 3 || int(p["requested_from_step"].(float64)) != 3 ||
		int(p["checkpoint_step"].(float64)) != 3 || p["override"] != "重新执行第 3 步" {
		t.Fatalf("unexpected resume payload: %s", cap.RawBody)
	}
	cp, _ := p["checkpoint"].(map[string]any)
	if cp == nil || cp["at"] != float64(3) {
		t.Fatalf("resume payload missing checkpoint state: %s", cap.RawBody)
	}
	meta, _ := p["checkpoint_meta"].(map[string]any)
	if meta == nil || meta["side_effects"] != model.SideEffectsIrreversible || meta["forkable"] != true ||
		meta["agent_version"] != "v2" {
		t.Fatalf("resume payload missing checkpoint meta: %s", cap.RawBody)
	}

	status, raw = e.read("/api/v1/runs/" + child.ID + "/events")
	wantStatus(t, status, http.StatusOK, raw)
	events := decode[struct {
		Events []model.Event `json:"events"`
	}](t, raw).Events
	if len(events) != 2 || events[0].StepID != 1 || events[1].StepID != 2 {
		t.Fatalf("resume child should only contain steps <3, got %+v", events)
	}

	// 子 run 从第 3 步重做：前缀最大 step=2，所以 step=3 合法。
	saved := e.appendEvents(child.ID, []model.Event{
		{NodeName: "Tool", EventType: "action", StepID: 3, Content: "redo step 3"},
	}, http.StatusCreated)
	if len(saved) != 1 || saved[0].Seq != 3 || saved[0].StepID != 3 {
		t.Fatalf("child did not continue at the fork step: %+v", saved)
	}

	// 幂等重试返回已有子 run，不重复回调。
	_, raw = e.fork(parent.ID, map[string]any{
		"from_step": 3, "allow_side_effects": true, "override": "重新执行第 3 步", "idempotency_key": "resume-fork-1",
	}, http.StatusOK)
	if again := decode[model.Run](t, raw); again.ID != child.ID {
		t.Fatalf("idempotent retry returned different child")
	}
	time.Sleep(200 * time.Millisecond)
	if agent.count() != 1 {
		t.Fatalf("idempotent fork retry must not trigger another callback, got %d", agent.count())
	}
}

func TestEventsIdempotencyStepOrderAndTerminal(t *testing.T) {
	e := newTestEnv(t, nil)
	run := e.createRun(map[string]any{
		"agent_name": "test", "idempotency_key": "event-run-1",
	}, http.StatusCreated)

	batch := []model.Event{
		{ClientEventID: "e1", NodeName: "Input", EventType: "start", StepID: 1, Content: "first"},
		{ClientEventID: "e2", NodeName: "LLM", EventType: "thought", StepID: 2, Content: "second"},
	}
	first := e.appendEvents(run.ID, batch, http.StatusCreated)
	if len(first) != 2 || first[0].Seq != 1 || first[1].Seq != 2 {
		t.Fatalf("unexpected first batch: %+v", first)
	}
	second := e.appendEvents(run.ID, batch, http.StatusCreated)
	if len(second) != 2 || second[0].Seq != 1 || second[1].Seq != 2 {
		t.Fatalf("idempotent retry returned different seq: %+v", second)
	}
	status, raw := e.read("/api/v1/runs/" + run.ID + "/events")
	wantStatus(t, status, http.StatusOK, raw)
	all := decode[struct {
		Events []model.Event `json:"events"`
	}](t, raw).Events
	if len(all) != 2 {
		t.Fatalf("idempotent retry appended duplicates: %d events", len(all))
	}

	status, _, raw = e.do(http.MethodPost, "/api/v1/runs/"+run.ID+"/events", testAPIKey,
		map[string]any{"events": []model.Event{{ClientEventID: "e3", NodeName: "X", EventType: "thought", StepID: 1}}})
	wantErrCode(t, status, raw, http.StatusBadRequest, "step_out_of_order")

	// finish 事件让 run 结束；随后新的写入必须被拒绝，
	// 但同一 client_event_id 的重试仍然幂等成功。
	e.appendEvents(run.ID, []model.Event{
		{ClientEventID: "e4", NodeName: "Output", EventType: "finish", StepID: 3, Content: "done"},
	}, http.StatusCreated)
	status, raw = e.read("/api/v1/runs/" + run.ID)
	wantStatus(t, status, http.StatusOK, raw)
	if current := decode[model.Run](t, raw); current.Status != model.StatusCompleted {
		t.Fatalf("run should be completed after finish event, got %q", current.Status)
	}

	retried := e.appendEvents(run.ID, []model.Event{
		{ClientEventID: "e4", NodeName: "Output", EventType: "finish", StepID: 3, Content: "done"},
	}, http.StatusCreated)
	if len(retried) != 1 || retried[0].Seq != 3 {
		t.Fatalf("terminal finish-event retry must return the stored event, got %+v", retried)
	}

	status, _, raw = e.do(http.MethodPost, "/api/v1/runs/"+run.ID+"/events", testAPIKey,
		map[string]any{"events": []model.Event{{NodeName: "Late", EventType: "observation", StepID: 4}}})
	wantErrCode(t, status, raw, http.StatusConflict, "run_finished")

	status, _, raw = e.do(http.MethodPost, "/api/v1/runs/"+run.ID+"/checkpoint", testAPIKey,
		map[string]any{"step_id": 4, "state": map[string]any{"x": 1}})
	wantErrCode(t, status, raw, http.StatusConflict, "run_finished")

	status, _, raw = e.do(http.MethodPost, "/api/v1/runs/"+run.ID+"/finish", testAPIKey,
		map[string]any{"status": model.StatusCompleted})
	wantStatus(t, status, http.StatusOK, raw)
	if out := decode[map[string]any](t, raw); out["idempotent"] != true {
		t.Fatalf("same-status finish should be idempotent, got %s", raw)
	}

	status, _, raw = e.do(http.MethodPost, "/api/v1/runs/"+run.ID+"/finish", testAPIKey,
		map[string]any{"status": model.StatusFailed})
	wantErrCode(t, status, raw, http.StatusConflict, "run_finished")

	// 空 batch 校验
	status, _, raw = e.do(http.MethodPost, "/api/v1/runs/"+run.ID+"/events", testAPIKey,
		map[string]any{"events": []model.Event{}})
	wantErrCode(t, status, raw, http.StatusBadRequest, "invalid_batch")
}

func TestForkCallbackRetryAndFailure(t *testing.T) {
	e := newTestEnv(t, nil)
	agent := newFakeAgent(t, testCallbackKey, http.StatusInternalServerError)

	parent := e.createRun(map[string]any{
		"agent_name":  "resumable",
		"resume_mode": model.ResumeResume,
		"resume_url":  agent.server.URL,
	}, http.StatusCreated)
	e.appendEvents(parent.ID, []model.Event{
		{NodeName: "Input", EventType: "start", StepID: 1, Content: "one"},
	}, http.StatusCreated)
	status, _, raw := e.do(http.MethodPost, "/api/v1/runs/"+parent.ID+"/checkpoint", testAPIKey,
		map[string]any{"step_id": 1, "state": map[string]any{"at": 1}})
	wantStatus(t, status, http.StatusOK, raw)
	e.finish(parent.ID, model.StatusCompleted)

	_, raw = e.fork(parent.ID, map[string]any{"from_step": 1}, http.StatusCreated)
	child := decode[model.Run](t, raw)

	agent.waitCount(t, 3)
	waitFor(t, 5*time.Second, "child run to become failed", func() bool {
		got, err := e.st.GetRun(context.Background(), child.ID)
		return err == nil && got.Status == model.StatusFailed && got.FinishedAt != nil
	})
	if agent.count() != 3 {
		t.Fatalf("retryable 500 should be attempted 3 times, got %d", agent.count())
	}
	status, raw = e.read("/api/v1/runs/" + child.ID + "/events")
	wantStatus(t, status, http.StatusOK, raw)
	events := decode[struct {
		Events []model.Event `json:"events"`
	}](t, raw).Events
	found := false
	for _, ev := range events {
		if ev.NodeName == "Platform" && ev.EventType == "error" && ev.Status == "error" {
			found = true
			if !strings.Contains(ev.Content, "resume callback failed after 3 attempt(s): HTTP 500") {
				t.Fatalf("unexpected platform error content: %q", ev.Content)
			}
		}
	}
	if !found {
		t.Fatalf("platform failure should be visible as an error event, got %+v", events)
	}
}
