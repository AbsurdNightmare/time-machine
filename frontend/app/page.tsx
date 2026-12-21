'use client';

import { useEffect, useState } from 'react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { listRuns, startDemoRun } from '@/lib/api';
import type { Run } from '@/lib/types';
import { StatusText } from '@/components/StatusText';

export default function Home() {
  const router = useRouter();
  const [runs, setRuns] = useState<Run[]>([]);
  const [error, setError] = useState('');
  const [starting, setStarting] = useState(false);

  const refresh = async () => {
    try {
      setRuns(await listRuns());
      setError('');
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  };

  useEffect(() => {
    let alive = true;
    listRuns()
      .then((r) => {
        if (alive) {
          setRuns(r);
          setError('');
        }
      })
      .catch((e) => {
        if (alive) setError(e instanceof Error ? e.message : String(e));
      });
    return () => {
      alive = false;
    };
  }, []);

  const startDemo = async () => {
    setStarting(true);
    setError('');
    try {
      const run = await startDemoRun();
      router.push(`/runs/${run.id}`);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setStarting(false);
    }
  };

  const demoEnabled = process.env.NEXT_PUBLIC_TM_DEMO === '1';

  return (
    <div className="min-h-screen bg-canvas px-6 py-10 text-ink sm:px-8 lg:py-14">
      <div className="mx-auto w-full max-w-5xl">
        <header className="flex flex-wrap items-end justify-between gap-6 border-b border-rule pb-6">
          <div>
            <h1 className="text-[28px] font-semibold leading-none tracking-tight">
              Time Machine
            </h1>
            <p className="mt-3 text-sm leading-6 text-ink-muted">
              查看 Agent 的每一步执行，从任意一步重做。
            </p>
          </div>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={() => void refresh()}
              className="rounded-md border border-rule-strong bg-surface px-3.5 py-2 text-sm font-medium text-ink hover:border-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ink/25"
            >
              刷新列表
            </button>
            {demoEnabled && (
              <button
                type="button"
                onClick={startDemo}
                disabled={starting}
                className="rounded-md bg-ink px-3.5 py-2 text-sm font-medium text-white hover:bg-ink/90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ink/25 disabled:cursor-not-allowed disabled:bg-rule disabled:text-ink-muted"
              >
                {starting ? '正在创建…' : '运行示例'}
              </button>
            )}
          </div>
        </header>

        {error && (
          <p
            role="alert"
            className="mt-6 border-l-2 border-red-700 pl-3 text-sm leading-6 text-red-800"
          >
            {error}
          </p>
        )}

        <section aria-labelledby="runs-heading" className="mt-8">
          <div className="flex items-baseline justify-between gap-4">
            <h2 id="runs-heading" className="text-sm font-semibold">
              运行记录
            </h2>
            {runs.length > 0 && (
              <span className="font-mono text-[11px] text-ink-muted">
                {runs.length}
              </span>
            )}
          </div>

          {runs.length === 0 ? (
            <p className="mt-4 max-w-xl text-sm leading-6 text-ink-muted">
              {demoEnabled
                ? '还没有运行记录。点击“运行示例”开始。'
                : '还没有运行记录。Agent 启动一次运行后会显示在这里。'}
            </p>
          ) : (
            <ul className="mt-4 border-t border-rule">
              {runs.map((run) => (
                <li key={run.id} className="border-b border-rule">
                  <Link
                    href={`/runs/${run.id}`}
                    className="group block py-5 hover:bg-surface focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ink/25"
                  >
                    <div className="flex items-start justify-between gap-6">
                      <div className="min-w-0">
                        <h3 className="truncate text-[15px] font-medium leading-6 group-hover:underline group-hover:underline-offset-4">
                          {run.title}
                        </h3>
                        <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-ink-muted">
                          <span>{run.agent_name}</span>
                          <span aria-hidden="true">·</span>
                          <time dateTime={new Date(run.created_at).toISOString()}>
                            {new Date(run.created_at).toLocaleString()}
                          </time>
                          <span aria-hidden="true">·</span>
                          <code className="break-all font-mono text-[11px]">
                            {run.id}
                          </code>
                        </div>
                        {run.parent_run_id && (
                          <div className="mt-1 text-xs text-ink-muted">
                            {run.kind === 'subagent' ? '子 Agent' : '分支'}自{' '}
                            <code className="font-mono text-[11px]">
                              {run.parent_run_id}
                            </code>
                            {run.fork_from_step
                              ? `，从第 ${run.fork_from_step} 步开始`
                              : ''}
                          </div>
                        )}
                      </div>
                      <StatusText status={run.status} />
                    </div>
                  </Link>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>
    </div>
  );
}
