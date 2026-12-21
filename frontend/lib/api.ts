import type { ForkInfo, Run, TraceEvent } from './types';

// 浏览器只调用同源 Next BFF。上游地址、API Key、读 Key 都留在服务端。
async function fail(res: Response): Promise<never> {
  let message = `${res.status} ${res.statusText}`;
  try {
    const body = await res.json();
    message = body?.error?.message ?? message;
  } catch {
    // 非 JSON 错误，保留状态码
  }
  throw new Error(message);
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    ...init,
    headers: {
      ...(init?.body ? { 'Content-Type': 'application/json' } : {}),
      ...(init?.headers ?? {}),
    },
    cache: 'no-store',
  });
  if (!res.ok) await fail(res);
  return res.json() as Promise<T>;
}

export async function listRuns(): Promise<Run[]> {
  const data = await request<{ runs: Run[] }>('/api/proxy/runs');
  return data.runs;
}

export function getRun(id: string): Promise<Run> {
  return request<Run>(`/api/proxy/runs/${encodeURIComponent(id)}`);
}

export async function listEvents(
  id: string,
  afterSeq = 0,
): Promise<TraceEvent[]> {
  const data = await request<{ events: TraceEvent[] }>(
    `/api/proxy/runs/${encodeURIComponent(id)}/events?after_seq=${afterSeq}`,
  );
  return data.events;
}

export function getForkInfo(
  id: string,
  fromStep: number,
): Promise<ForkInfo> {
  return request<ForkInfo>(
    `/api/proxy/runs/${encodeURIComponent(id)}/fork-info?from_step=${fromStep}`,
  );
}

export async function startDemoRun(
  query = '查一下服务器故障',
): Promise<Run> {
  return request<Run>('/api/demo/runs', {
    method: 'POST',
    body: JSON.stringify({ query }),
  });
}

export async function forkRun(
  runID: string,
  params: {
    fromStep: number;
    override: string;
    allowSideEffects: boolean;
    idempotencyKey: string;
  },
): Promise<Run> {
  return request<Run>(`/api/runs/${encodeURIComponent(runID)}/fork`, {
    method: 'POST',
    body: JSON.stringify({
      from_step: params.fromStep,
      override: params.override,
      allow_side_effects: params.allowSideEffects,
      idempotency_key: params.idempotencyKey,
    }),
  });
}

// 手写 SSE 解析：便于 AbortController 取消，不依赖 EventSource 的自动重连。
export async function streamRun(
  runID: string,
  afterSeq: number,
  onEvent: (event: TraceEvent) => void,
  signal?: AbortSignal,
): Promise<void> {
  const res = await fetch(
    `/api/proxy/runs/${encodeURIComponent(runID)}/stream?after_seq=${afterSeq}`,
    { headers: { Accept: 'text/event-stream' }, signal, cache: 'no-store' },
  );
  if (!res.ok || !res.body) {
    await fail(res);
    return;
  }

  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';

  while (true) {
    const { done, value } = await reader.read();
    if (done) break;

    buffer += decoder.decode(value, { stream: true });
    const frames = buffer.split('\n\n');
    buffer = frames.pop() ?? '';

    for (const frame of frames) {
      const line = frame.split('\n').find((l) => l.startsWith('data: '));
      if (!line) continue;
      const raw = line.slice(6).trim();
      if (!raw) continue;

      const msg = JSON.parse(raw) as TraceEvent | { type: 'done' };
      if ('type' in msg && msg.type === 'done') {
        return;
      }
      onEvent(msg as TraceEvent);
    }
  }
}
