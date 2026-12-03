package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

type TraceEvent struct {
	StepID    int    `json:"step_id"`
	NodeName  string `json:"node_name"`
	EventType string `json:"event_type"`
	Content   string `json:"content"`
	Timestamp int64  `json:"timestamp"`
}

var (
	traceStore = make(map[string][]TraceEvent)
	storeMutex sync.RWMutex
)

func main() {
	http.HandleFunc("/api/run", handleRun)
	http.HandleFunc("/api/history", handleHistory)
	http.HandleFunc("/api/fork", handleFork)

	fmt.Println("🚀 Time-Machine Backend running on :8888")
	log.Fatal(http.ListenAndServe(":8888", nil))
}

func handleRun(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported!", http.StatusInternalServerError)
		return
	}

	var req struct {
		Query string `json:"query"`
	}
	json.NewDecoder(r.Body).Decode(&req)

	runID := fmt.Sprintf("%d", time.Now().UnixNano())
	fmt.Fprintf(w, "data: {\"type\":\"init\",\"run_id\":\"%s\"}\n\n", runID)
	flusher.Flush()

	events := []TraceEvent{
		{StepID: 1, NodeName: "Input", EventType: "start", Content: "收到用户指令: " + req.Query},
		{StepID: 2, NodeName: "LLM", EventType: "thought", Content: "分析用户意图，决定调用系统工具..."},
		{StepID: 3, NodeName: "Tool", EventType: "action", Content: "执行命令: get_system_metrics"},
		{StepID: 4, NodeName: "LLM", EventType: "thought", Content: "获取到 CPU 99%，正在生成排障方案..."},
		{StepID: 5, NodeName: "Output", EventType: "finish", Content: "服务器 CPU 过高，建议清理缓存。"},
	}

	storeMutex.Lock()
	traceStore[runID] = []TraceEvent{}
	storeMutex.Unlock()

	for _, evt := range events {
		evt.Timestamp = time.Now().UnixMilli()
		data, _ := json.Marshal(evt)
		fmt.Fprintf(w, "data: %s\n\n", data)
		flusher.Flush()

		storeMutex.Lock()
		traceStore[runID] = append(traceStore[runID], evt)
		storeMutex.Unlock()

		time.Sleep(500 * time.Millisecond)
	}
}

func handleHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	runID := r.URL.Query().Get("run_id")

	storeMutex.RLock()
	events, exists := traceStore[runID]
	storeMutex.RUnlock()

	if !exists {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(events)
}

func handleFork(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	if r.Method == http.MethodOptions { w.WriteHeader(http.StatusOK); return }

	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)

	var req struct {
		ForkFromStep int    `json:"fork_from_step"`
		NewContent   string `json:"new_content"`
	}
	json.NewDecoder(r.Body).Decode(&req)

	newRunID := fmt.Sprintf("fork-%d", time.Now().UnixNano())
	fmt.Fprintf(w, "data: {\"type\":\"init\",\"run_id\":\"%s\"}\n\n", newRunID)
	flusher.Flush()

	forkEvents := []TraceEvent{
		{StepID: req.ForkFromStep, NodeName: "User (Forked)", EventType: "start", Content: "人工介入修改: " + req.NewContent},
		{StepID: req.ForkFromStep + 1, NodeName: "LLM (Re-Act)", EventType: "thought", Content: "接收到人工修改，重新规划路线..."},
		{StepID: req.ForkFromStep + 2, NodeName: "Tool (Re-Run)", EventType: "action", Content: "安全执行新参数: " + req.NewContent},
		{StepID: req.ForkFromStep + 3, NodeName: "Output (New)", EventType: "finish", Content: "基于新参数的分支执行完毕。"},
	}

	for _, evt := range forkEvents {
		evt.Timestamp = time.Now().UnixMilli()
		data, _ := json.Marshal(evt)
		fmt.Fprintf(w, "data: %s\n\n", data)
		flusher.Flush()
		time.Sleep(800 * time.Millisecond)
	}
}
