import { Suspense } from 'react';
import { RunRoute } from './workspace';

export default function RunPage() {
  return (
    <Suspense
      fallback={<div className="p-8 text-sm text-gray-500">加载运行…</div>}
    >
      <RunRoute />
    </Suspense>
  );
}
