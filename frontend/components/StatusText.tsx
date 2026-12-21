import type { Run } from '@/lib/types';

const STYLES: Record<Run['status'], string> = {
  running: 'text-ink',
  completed: 'text-ink-muted',
  failed: 'font-medium text-red-700',
  canceled: 'text-ink-muted',
};

/**
 * 状态只做文字说明：只有失败状态需要强调，其余状态保持中性。
 */
export function StatusText({ status }: { status: Run['status'] }) {
  return (
    <span className={`font-mono text-xs ${STYLES[status] ?? STYLES.canceled}`}>
      {status}
    </span>
  );
}
