package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"backend/internal/model"
)

func (s *Server) handleDemoRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query string `json:"query"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req)
	if req.Query == "" {
		req.Query = "查一下服务器故障"
	}

	run := &model.Run{
		ID:         model.NewRunID(),
		AgentName:  "demo-agent",
		Title:      "示例运行",
		Input:      req.Query,
		Status:     model.StatusRunning,
		Metadata:   json.RawMessage(`{"demo":true}`),
		ResumeMode: model.ResumeNone,
		CreatedAt:  model.NowMS(),
	}
	if err := s.store.CreateRun(r.Context(), run); err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}

	go s.playDemo(run.ID, req.Query)
	writeJSON(w, http.StatusAccepted, run)
}

func (s *Server) playDemo(runID, query string) {
	steps := []model.Event{
		{NodeName: "Input", EventType: "start", Content: "收到用户指令: " + query, StepID: 1},
		{NodeName: "LLM", EventType: "thought", Content: "分析用户意图，决定调用系统工具...", StepID: 2},
		{NodeName: "Tool", EventType: "action", Content: "执行命令: get_system_metrics", StepID: 3},
		{NodeName: "Tool", EventType: "observation", Content: "CPU 99%, MEM 61%", StepID: 3},
		{NodeName: "LLM", EventType: "thought", Content: "获取到 CPU 99%，正在生成排障方案...", StepID: 4},
		{NodeName: "Output", EventType: "finish", Content: "服务器 CPU 过高，建议清理缓存并扩容。", StepID: 5},
	}

	var prevSeq int64
	var prevStep int
	for _, e := range steps {
		time.Sleep(600 * time.Millisecond)

		// observation 连到同一步的 action 上，演示 parent_seq 的用法。
		if e.EventType == "observation" && e.StepID == prevStep {
			p := prevSeq
			e.ParentSeq = &p
		}
		saved, err := s.store.AppendEvents(context.Background(), runID, []model.Event{e})
		if err != nil {
			return
		}
		for _, x := range saved {
			s.hub.Publish(runID, x)
			prevSeq = x.Seq
			prevStep = x.StepID
		}
		// 先落 finish 事件再改状态，SSE 不会提前收尾而漏掉最后一条事件。
		if e.EventType == "finish" {
			now := model.NowMS()
			_, _ = s.store.TransitionRunStatus(context.Background(), runID,
				model.StatusRunning, model.StatusCompleted, &now)
		}
	}
}
