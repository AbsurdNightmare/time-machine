export type RunStatus = 'running' | 'completed' | 'failed' | 'canceled';
export type ResumeMode = 'none' | 'replay' | 'resume';
export type RunKind = 'root' | 'fork' | 'subagent';
export type SideEffects = 'none' | 'idempotent' | 'irreversible';

export interface Run {
  id: string;
  parent_run_id?: string;
  kind?: RunKind;
  agent_version?: string;
  fork_from_step?: number;
  fork_requested_step?: number;
  checkpoint_step?: number;
  agent_name: string;
  title: string;
  input: string;
  status: RunStatus;
  metadata?: unknown;
  override?: string;
  resume_mode: ResumeMode;
  created_at: number;
  finished_at?: number;
}

export interface TraceEvent {
  id: number;
  run_id: string;
  seq: number;
  step_id: number;
  parent_seq?: number;
  node_name: string;
  event_type: string;
  content: string;
  payload?: unknown;
  status: string;
  timestamp: number;
  client_event_id?: string;
}

export interface ForkInfoCheckpoint {
  step_id: number;
  forkable: boolean;
  side_effects: SideEffects;
  agent_version?: string;
  schema_version: number;
  created_at: number;
}

// 平台对一次 fork 的实际执行语义：
// - resume: 恢复到 from_step 之前最近的 checkpoint，并重做 checkpoint 所在的那一步；
// - replay: 复制 step_id < from_step 的录制事件，Agent 按录制前缀重放；
// - 任何情况下都不会静默从第 1 步重新开始。
export interface ForkInfo {
  run_id: string;
  mode: ResumeMode;
  requested_from_step: number;
  fork_from_step: number;
  checkpoint?: ForkInfoCheckpoint;
  can_fork: boolean;
  reason?: string;
  message?: string;
  requires_confirmation: boolean;
}
