package model

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"
)

const (
	StatusRunning   = "running"
	StatusCompleted = "completed"
	StatusFailed    = "failed"
	StatusCanceled  = "canceled"
)

const (
	ResumeNone   = "none"
	ResumeReplay = "replay"
	ResumeResume = "resume"
)

const (
	KindRoot     = "root"
	KindFork     = "fork"
	KindSubagent = "subagent"
)

const (
	SideEffectsNone         = "none"
	SideEffectsIdempotent   = "idempotent"
	SideEffectsIrreversible = "irreversible"
)

// CheckpointSchemaVersion 是平台默认理解的 checkpoint 元数据版本。
// Agent 可以用更大的版本声明自己写入的 state 需要更新的恢复逻辑。
const CheckpointSchemaVersion = 1

// Run 是一次 Agent 任务的索引。
// ResumeURL 只在服务端使用，任何读接口都不能返回它。
type Run struct {
	ID                string          `json:"id"`
	ParentRunID       string          `json:"parent_run_id,omitempty"`
	Kind              string          `json:"kind,omitempty"`
	AgentVersion      string          `json:"agent_version,omitempty"`
	ForkFromStep      int             `json:"fork_from_step,omitempty"`
	ForkRequestedStep int             `json:"fork_requested_step,omitempty"`
	CheckpointStep    int             `json:"checkpoint_step,omitempty"`
	AgentName         string          `json:"agent_name"`
	Title             string          `json:"title"`
	Input             string          `json:"input"`
	Status            string          `json:"status"`
	Metadata          json.RawMessage `json:"metadata,omitempty"`
	Override          string          `json:"override,omitempty"`
	ResumeURL         string          `json:"-"`
	ResumeMode        string          `json:"resume_mode"`
	IdempotencyKey    string          `json:"idempotency_key,omitempty"`
	CreatedAt         int64           `json:"created_at"`
	FinishedAt        *int64          `json:"finished_at,omitempty"`
}

// Event 是一条轨迹事件。
// Seq 由平台分配；StepID 由 Agent 决定（用于 checkpoint/fork）；
// ParentSeq 用来表达并行/树状轨迹，不填则链到上一条。
type Event struct {
	ID            int64           `json:"id"`
	RunID         string          `json:"run_id"`
	Seq           int64           `json:"seq"`
	StepID        int             `json:"step_id"`
	ParentSeq     *int64          `json:"parent_seq,omitempty"`
	NodeName      string          `json:"node_name"`
	EventType     string          `json:"event_type"`
	Content       string          `json:"content"`
	Payload       json.RawMessage `json:"payload,omitempty"`
	Status        string          `json:"status"`
	Timestamp     int64           `json:"timestamp"`
	ClientEventID string          `json:"client_event_id,omitempty"`
}

// CheckpointMeta 描述 checkpoint 的恢复安全属性。
// checkpoint step N 的含义是：状态处于“即将执行第 N 步之前”。
type CheckpointMeta struct {
	Forkable      bool   `json:"forkable"`
	SideEffects   string `json:"side_effects"`
	AgentVersion  string `json:"agent_version,omitempty"`
	SchemaVersion int    `json:"schema_version,omitempty"`
}

type Checkpoint struct {
	RunID     string
	StepID    int
	State     json.RawMessage
	Meta      CheckpointMeta
	CreatedAt int64
}

func NowMS() int64 {
	return time.Now().UnixMilli()
}

// NewRunID 生成 24 位十六进制的不可猜 ID。
func NewRunID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "run_" + hex.EncodeToString(b)
}
