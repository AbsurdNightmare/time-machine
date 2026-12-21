package hub

import (
	"sync"

	"backend/internal/model"
)

// Hub 是一个按 run 分组的进程内发布订阅中心。
// 它不持久化；历史事件由 Store 负责，SSE 连接会先补历史再订阅实时。
type Hub struct {
	mu   sync.RWMutex
	subs map[string]map[chan model.Event]struct{}
}

func New() *Hub {
	return &Hub{subs: make(map[string]map[chan model.Event]struct{})}
}

// Subscribe 返回一个事件通道和取消函数。
// 取消只做删除、不 close，避免与 Publish 发生 send-on-closed-channel。
func (h *Hub) Subscribe(runID string) (<-chan model.Event, func()) {
	ch := make(chan model.Event, 128)

	h.mu.Lock()
	if h.subs[runID] == nil {
		h.subs[runID] = make(map[chan model.Event]struct{})
	}
	h.subs[runID][ch] = struct{}{}
	h.mu.Unlock()

	return ch, func() {
		h.mu.Lock()
		delete(h.subs[runID], ch)
		if len(h.subs[runID]) == 0 {
			delete(h.subs, runID)
		}
		h.mu.Unlock()
	}
}

func (h *Hub) Publish(runID string, e model.Event) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs[runID] {
		select {
		case ch <- e:
		default:
			// 慢消费者丢弃这一条；前端断线重连时用 after_seq 补齐。
		}
	}
}
