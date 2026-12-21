'use client';

import { useCallback, useEffect, useRef, useState } from 'react';
import Link from 'next/link';
import { useParams, useRouter } from 'next/navigation';
import {
  forkRun,
  getForkInfo,
  getRun,
  listEvents,
  streamRun,
} from '@/lib/api';
import type { ForkInfo, Run, TraceEvent } from '@/lib/types';
import { TraceGraph } from '@/components/TraceGraph';
import { StatusText } from '@/components/StatusText';

const REASON_TEXT: Record<string, string> = {
  resume_not_supported: '该 Agent 未声明 resume_url（resume_mode=none），无法分叉。',
  run_not_terminal: '父 run 还在运行，完成/失败/取消后才能分叉。',
  step_not_found: '这个 step_id 在该 run 中不存在。',
  checkpoint_not_found:
    '该步之前没有可用 checkpoint；平台不会静默从第 1 步重跑，已拒绝分叉。',
  checkpoint_not_forkable: '最近的 checkpoint 被 Agent 标记为不可 fork。',
  callback_not_allowed: 'resume_url 被当前回调策略拦截。',
  side_effects_require_confirmation:
    '本次分叉可能重复执行不可逆副作用，请确认后再继续。',
};

function newIdempotencyKey(): string {
  if (typeof crypto !== 'undefined' && 'randomUUID' in crypto) {
    return crypto.randomUUID();
  }
  return `${Date.now()}-${Math.random().toString(36).slice(2)}`;
}

function ArrowLeftIcon() {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.5"
      strokeLinecap="round"
      strokeLinejoin="round"
      className="h-3.5 w-3.5"
    >
      <path d="M9.75 3.25 5 8l4.75 4.75" />
    </svg>
  );
}

// 用 key 让不同 run 的工作台彻底重挂载，避免跨 run 残留状态。
export function RunRoute() {
  const { id } = useParams<{ id: string }>();
  return <RunWorkspace key={id} id={id} />;
}

export function RunWorkspace({ id }: { id: string }) {
  const router = useRouter();

  const [run, setRun] = useState<Run | null>(null);
  const [events, setEvents] = useState<TraceEvent[]>([]);
  const [parentStepEvents, setParentStepEvents] = useState<TraceEvent[]>([]);
  const [selected, setSelected] = useState<TraceEvent | null>(null);
  // null = 跟随最新；数字 = 用户拖动时间轴后停在第 N 条
  const [scrub, setScrub] = useState<number | null>(null);
  const [override, setOverride] = useState('');
  const [forking, setForking] = useState(false);
  const [forkInfoState, setForkInfoState] = useState<{
    key: string;
    info?: ForkInfo;
    error?: string;
  } | null>(null);
  const [confirmSideEffects, setConfirmSideEffects] = useState(false);
  const [forkKey, setForkKey] = useState<string | null>(null);
  const [error, setError] = useState('');
  const forkInFlight = useRef(false);

  const visible = scrub === null ? events.length : Math.min(scrub, events.length);

  // 拉 run 元信息（标题、状态、resume_mode）
  useEffect(() => {
    let alive = true;
    getRun(id)
      .then((r) => {
        if (alive) setRun(r);
      })
      .catch((e) => {
        if (alive) setError(e instanceof Error ? e.message : String(e));
      });
    return () => {
      alive = false;
    };
  }, [id]);

  // 订阅事件：从 0 开始，服务端会先补历史再推实时，前端按 seq 去重。
  useEffect(() => {
    const ctrl = new AbortController();

    streamRun(
      id,
      0,
      (e) => {
        setEvents((prev) => {
          if (prev.some((x) => x.seq === e.seq)) return prev;
          return [...prev, e].sort((a, b) => a.seq - b.seq);
        });
      },
      ctrl.signal,
    )
      .catch((e) => {
        if (!ctrl.signal.aborted) {
          setError(e instanceof Error ? e.message : String(e));
        }
      })
      .finally(() => {
        if (!ctrl.signal.aborted) {
          getRun(id).then(setRun).catch(() => {});
        }
      });

    return () => ctrl.abort();
  }, [id]);

  // 子 run 显示父 run 被选中的那一步原内容，方便对比。
  const selectedForkStep = run?.fork_requested_step ?? run?.fork_from_step;
  const runID = run?.id ?? '';
  const runStatus = run?.status ?? '';
  const selectedStepID = selected?.step_id ?? 0;
  const forkInfoKey = `${runID}:${runStatus}:${selectedStepID}`;
  const forkInfo =
    forkInfoState?.key === forkInfoKey ? (forkInfoState.info ?? null) : null;
  const forkInfoError =
    forkInfoState?.key === forkInfoKey ? (forkInfoState.error ?? '') : '';
  const forkInfoLoading =
    !!runID && selectedStepID > 0 && forkInfoState?.key !== forkInfoKey;
  useEffect(() => {
    const parentID = run?.parent_run_id;
    if (!parentID || !selectedForkStep) return;

    let alive = true;
    listEvents(parentID)
      .then((evs) => {
        if (alive) {
          setParentStepEvents(
            evs.filter((e) => e.step_id === selectedForkStep),
          );
        }
      })
      .catch(() => {});

    return () => {
      alive = false;
    };
  }, [run?.parent_run_id, selectedForkStep]);

  // 选中某个 step 后向平台确认：实际恢复到哪个 checkpoint、是否不可逆副作用。
  useEffect(() => {
    if (!runID || selectedStepID <= 0) return;

    let alive = true;
    const key = `${runID}:${runStatus}:${selectedStepID}`;
    getForkInfo(runID, selectedStepID)
      .then((info) => {
        if (!alive) return;
        setForkInfoState({ key, info });
        setConfirmSideEffects(false);
      })
      .catch((e) => {
        if (!alive) return;
        setForkInfoState({
          key,
          error: e instanceof Error ? e.message : String(e),
        });
      });

    return () => {
      alive = false;
    };
    // runStatus 用于父 run 结束后重新检查（running -> completed/failed）。
  }, [runID, runStatus, selectedStepID]);

  const doFork = useCallback(async () => {
    if (!run || !selected || !forkInfo?.can_fork) return;
    if (forkInfo.requires_confirmation && !confirmSideEffects) return;
    if (forkInFlight.current) return;
    forkInFlight.current = true;
    setForking(true);
    setError('');
    const idempotencyKey = forkKey ?? newIdempotencyKey();
    if (!forkKey) setForkKey(idempotencyKey);
    try {
      const child = await forkRun(run.id, {
        fromStep: selected.step_id,
        override,
        allowSideEffects:
          forkInfo.requires_confirmation && confirmSideEffects,
        idempotencyKey,
      });
      router.push(`/runs/${child.id}`);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      forkInFlight.current = false;
      setForking(false);
    }
  }, [
    run,
    selected,
    forkInfo,
    confirmSideEffects,
    forkKey,
    override,
    router,
  ]);

  return (
    <div className="flex h-screen w-screen bg-canvas text-ink">
      <aside className="w-[420px] max-w-[46vw] shrink-0 overflow-y-auto border-r border-rule bg-surface px-6 py-6">
        <Link
          href="/"
          className="inline-flex w-fit items-center gap-1.5 text-xs font-medium text-ink-muted hover:text-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ink/25"
        >
          <ArrowLeftIcon />
          全部运行
        </Link>

        <h1 className="mt-4 break-words pr-2 text-[22px] font-semibold leading-8 tracking-tight">
          {run?.title ?? '加载中…'}
        </h1>

        {run && (
          <dl className="mt-5 space-y-1.5 text-[13px] leading-5">
            <div className="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-3">
              <dt className="text-ink-muted">Agent: </dt>
              <dd className="truncate font-medium">{run.agent_name}</dd>
            </div>
            <div className="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-3">
              <dt className="text-ink-muted">运行: </dt>
              <dd className="break-all font-mono text-xs">{run.id}</dd>
            </div>
            <div className="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-3">
              <dt className="text-ink-muted">状态: </dt>
              <dd>
                <StatusText status={run.status} />
              </dd>
            </div>
            {run.kind && run.kind !== 'root' && (
              <div className="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-3">
                <dt className="text-ink-muted">类型: </dt>
                <dd>{run.kind}</dd>
              </div>
            )}
            {run.agent_version && (
              <div className="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-3">
                <dt className="text-ink-muted">Agent 版本: </dt>
                <dd className="truncate font-mono text-xs">
                  {run.agent_version}
                </dd>
              </div>
            )}
            <div className="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-3">
              <dt className="text-ink-muted">恢复模式: </dt>
              <dd>
                {run.resume_mode === 'resume'
                  ? 'resume（从 checkpoint 恢复）'
                  : run.resume_mode === 'replay'
                    ? 'replay（用录制前缀重放）'
                    : 'none（仅回放，不可分叉）'}
              </dd>
            </div>
            {run.parent_run_id && (
              <div className="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-3">
                <dt className="text-ink-muted">父运行: </dt>
                <dd>
                  <Link
                    className="break-all font-mono text-xs text-ink underline decoration-rule-strong underline-offset-2 hover:decoration-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ink/25"
                    href={`/runs/${run.parent_run_id}`}
                  >
                    {run.parent_run_id}
                  </Link>
                </dd>
              </div>
            )}
            {run.fork_requested_step ? (
              <div className="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-3">
                <dt className="text-ink-muted">选择重做: </dt>
                <dd>第 {run.fork_requested_step} 步</dd>
              </div>
            ) : null}
            {run.fork_from_step ? (
              <div className="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-3">
                <dt className="text-ink-muted">实际分叉点: </dt>
                <dd>{`第 ${run.fork_from_step} 步${
                  run.resume_mode === 'resume'
                    ? '（checkpoint）'
                    : '（replay）'
                }`}</dd>
              </div>
            ) : null}
          </dl>
        )}

        {selectedForkStep ? (
          <section className="mt-6 border-t border-rule pt-4 text-xs leading-5">
            <h2 className="text-[13px] font-semibold">
              父运行第 {selectedForkStep} 步原内容
            </h2>
            {run?.resume_mode === 'resume' &&
              run.fork_from_step &&
              run.fork_requested_step &&
              run.fork_from_step !== run.fork_requested_step && (
                <p className="mt-2 border-l-2 border-amber-600 pl-3 text-amber-800">
                  {`实际从第 ${run.fork_from_step} 步的 checkpoint 重做（所选为第 ${run.fork_requested_step} 步）。`}
                </p>
              )}
            <div className="mt-2 space-y-2">
              {parentStepEvents.length > 0 ? (
                parentStepEvents.map((e) => (
                  <div
                    key={e.seq}
                    className="whitespace-pre-wrap break-words text-ink"
                  >
                    {e.node_name}: {e.content}
                  </div>
                ))
              ) : (
                <p className="text-ink-muted">无 / 加载中</p>
              )}
            </div>
            {run?.override && (
              <p className="mt-3 text-ink">
                <span className="font-semibold">本次干预:</span> {run.override}
              </p>
            )}
          </section>
        ) : null}

        <hr className="my-6 border-rule" />

        <h2 className="text-[13px] font-semibold">节点详情</h2>
        {selected ? (
          <div className="mt-4 space-y-4 text-sm">
            <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
              <strong className="font-semibold">{selected.node_name}</strong>
              <span className="text-ink-muted">· {selected.event_type}</span>
            </div>
            <pre className="max-h-40 overflow-auto whitespace-pre-wrap break-words border-l border-rule-strong pl-3 font-mono text-xs leading-5">
              {selected.content}
            </pre>
            <div className="font-mono text-[11px] text-ink-muted">
              step {selected.step_id} · seq {selected.seq}
            </div>

            <div className="space-y-3 border-t border-rule pt-4">
              <h3 className="text-sm font-semibold">
                重做第 {selected.step_id} 步（Fork）
              </h3>
              <textarea
                className="h-24 w-full resize-y rounded-md border border-rule-strong bg-surface px-3 py-2 text-xs leading-5 text-ink placeholder:text-ink-muted focus:border-ink focus:outline-none focus:ring-2 focus:ring-ink/10"
                value={override}
                onChange={(e) => {
                  setOverride(e.target.value);
                  setForkKey(null);
                }}
                placeholder="可选：告诉 Agent 这次要改做什么，留空则按原任务继续"
              />

              {forkInfoLoading && (
                <p className="text-xs text-ink-muted">正在检查可恢复点…</p>
              )}
              {forkInfoError && (
                <p
                  role="alert"
                  className="border-l-2 border-red-700 pl-3 text-xs leading-5 text-red-800"
                >
                  检查分叉点失败：{forkInfoError}
                </p>
              )}
              {forkInfo && !forkInfo.can_fork && (
                <p className="border-l-2 border-amber-600 pl-3 text-xs leading-5 text-amber-800">
                  {REASON_TEXT[forkInfo.reason ?? ''] ??
                    forkInfo.message ??
                    '当前不能分叉。'}
                </p>
              )}
              {forkInfo?.can_fork && (
                <div className="space-y-1.5 border-l-2 border-rule-strong pl-3 text-xs leading-5">
                  {forkInfo.mode === 'replay' ? (
                    <>
                      <p className="font-medium">
                        {`Replay 分叉：从第 ${forkInfo.fork_from_step} 步继续`}
                      </p>
                      <p>{`平台复制 step_id < ${forkInfo.fork_from_step} 的录制事件；不恢复 checkpoint。Agent 需按录制前缀重放，再从第 ${forkInfo.fork_from_step} 步开始。`}</p>
                      <p className="text-amber-800">
                        {`Replay 会重新执行第 ${forkInfo.fork_from_step} 步及之后的逻辑，可能重复外部副作用，请确认后再分叉。`}
                      </p>
                    </>
                  ) : (
                    <>
                      <p className="font-medium">
                        {`Resume 分叉：实际从 checkpoint 第 ${forkInfo.fork_from_step} 步恢复并重做`}
                      </p>
                      {forkInfo.fork_from_step !== selected.step_id && (
                        <p className="text-amber-800">
                          {`第 ${selected.step_id} 步没有 checkpoint，实际恢复点更早；第 ${forkInfo.fork_from_step}–${selected.step_id} 步之间的副作用可能重复。`}
                        </p>
                      )}
                      {forkInfo.checkpoint && (
                        <p>
                          {`副作用声明：${
                            forkInfo.checkpoint.side_effects === 'irreversible'
                              ? '不可逆（重试可能重复执行）'
                              : forkInfo.checkpoint.side_effects ===
                                  'idempotent'
                                ? '幂等（可安全重试）'
                                : '无'
                          }`}
                        </p>
                      )}
                    </>
                  )}
                </div>
              )}
              {forkInfo?.requires_confirmation && (
                <label className="flex items-start gap-2.5 border-l-2 border-amber-600 pl-3 text-xs leading-5 text-amber-800">
                  <input
                    type="checkbox"
                    className="mt-0.5 h-3.5 w-3.5 shrink-0 accent-ink"
                    checked={confirmSideEffects}
                    onChange={(e) => setConfirmSideEffects(e.target.checked)}
                  />
                  <span>
                    我确认：本次分叉可能重复执行不可逆副作用（发消息、扣费、写库等），
                    包括 Replay 重新执行。
                  </span>
                </label>
              )}
              <button
                type="button"
                onClick={() => void doFork()}
                disabled={
                  !run ||
                  selected.step_id <= 0 ||
                  !forkInfo?.can_fork ||
                  forkInfoLoading ||
                  forking ||
                  (forkInfo.requires_confirmation && !confirmSideEffects)
                }
                className="w-full cursor-pointer rounded-md bg-ink px-3 py-2.5 text-sm font-medium text-white hover:bg-ink/90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ink/25 disabled:cursor-not-allowed disabled:bg-rule disabled:text-ink-muted"
              >
                {forking
                  ? '创建分支中…'
                  : forkInfo?.can_fork
                    ? forkInfo.mode === 'replay'
                      ? `从第 ${forkInfo.fork_from_step} 步重放并分叉`
                      : `从第 ${forkInfo.fork_from_step} 步重做（分叉）`
                    : '从此刻分叉重跑'}
              </button>
              {selected.step_id <= 0 && (
                <p className="border-l-2 border-amber-600 pl-3 text-xs leading-5 text-amber-800">
                  该事件没有 step_id，不能作为分叉点。
                </p>
              )}
            </div>
          </div>
        ) : (
          <p className="mt-3 text-sm leading-6 text-ink-muted">
            点击图上的节点开始调试
          </p>
        )}

        {error && (
          <p
            role="alert"
            className="mt-4 border-l-2 border-red-700 pl-3 text-xs leading-5 text-red-800"
          >
            {error}
          </p>
        )}
      </aside>

      <main className="relative flex min-w-0 flex-1 flex-col">
        <div className="flex-1">
          <TraceGraph
            events={events}
            visibleCount={visible}
            selectedSeq={selected?.seq ?? null}
            onSelect={(e) => {
              const stepChanged = selected?.step_id !== e.step_id;
              setSelected(e);
              if (stepChanged) {
                setOverride('');
                setConfirmSideEffects(false);
                setForkKey(null);
                setForkInfoState(null);
                setError('');
              }
            }}
          />
        </div>

        <div className="flex items-center gap-4 border-t border-rule bg-surface px-5 py-3">
          <input
            type="range"
            aria-label="事件时间轴"
            min={0}
            max={events.length}
            value={visible}
            onChange={(e) => setScrub(Number(e.target.value))}
            className="h-4 min-w-0 flex-1 cursor-pointer accent-ink"
          />
          <span className="w-14 text-right font-mono text-[11px] text-ink-muted">
            {visible}/{events.length}
          </span>
          {scrub !== null && (
            <button
              type="button"
              onClick={() => setScrub(null)}
              className="cursor-pointer rounded-md border border-rule-strong px-2.5 py-1 text-xs font-medium hover:border-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ink/25"
            >
              回到最新
            </button>
          )}
        </div>
      </main>
    </div>
  );
}
