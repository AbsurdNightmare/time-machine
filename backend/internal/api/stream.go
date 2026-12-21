package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"backend/internal/model"
	"backend/internal/store"
)

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")

	_, err := s.store.GetRun(r.Context(), runID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "run_not_found", "run not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "store_error", err.Error())
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after_seq"), 10, 64)

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming_unsupported", "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // 反向代理不缓冲
	w.WriteHeader(http.StatusOK)

	// 先订阅，再补历史：两步之间到达的事件会被通道接住，靠 seq 去重。
	ch, unsubscribe := s.hub.Subscribe(runID)
	defer unsubscribe()

	last := after
	history, err := s.store.ListEvents(r.Context(), runID, after)
	if err != nil {
		return
	}
	for _, e := range history {
		if e.Seq <= last {
			continue
		}
		writeSSE(w, e)
		last = e.Seq
	}
	flusher.Flush()

	// 历史补完后再确认一次状态，避免已结束的 run 让连接挂着。
	if cur, err := s.store.GetRun(r.Context(), runID); err == nil && isTerminal(cur.Status) {
		writeDone(w)
		flusher.Flush()
		return
	}

	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case e := <-ch:
			if e.Seq <= last {
				continue
			}
			writeSSE(w, e)
			last = e.Seq
			flusher.Flush()
			if e.EventType == "finish" {
				writeDone(w)
				flusher.Flush()
				return
			}
		case <-ticker.C:
			// 兜底：Agent 调了 /finish 但没有发 finish 事件时，轮询状态结束连接。
			cur, err := s.store.GetRun(r.Context(), runID)
			if err == nil && isTerminal(cur.Status) {
				if evs, err := s.store.ListEvents(r.Context(), runID, last); err == nil {
					for _, e := range evs {
						writeSSE(w, e)
						last = e.Seq
					}
				}
				writeDone(w)
				flusher.Flush()
				return
			}
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func isTerminal(status string) bool {
	return status == model.StatusCompleted ||
		status == model.StatusFailed ||
		status == model.StatusCanceled
}

func writeSSE(w io.Writer, e model.Event) {
	data, err := json.Marshal(e)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "data: %s\n\n", data)
}

func writeDone(w io.Writer) {
	fmt.Fprint(w, "data: {\"type\":\"done\"}\n\n")
}
