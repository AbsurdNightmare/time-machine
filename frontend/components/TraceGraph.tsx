'use client';

import { useMemo } from 'react';
import ReactFlow, {
  Controls,
  MarkerType,
  type Edge,
  type Node,
} from 'reactflow';
import 'reactflow/dist/style.css';
import type { TraceEvent } from '@/lib/types';

const COLS = 3;
const COL_GAP = 250;
const ROW_GAP = 180;

function gridPosition(index: number) {
  const row = Math.floor(index / COLS);
  const col = index % COLS;
  return {
    x: (row % 2 === 0 ? col : COLS - 1 - col) * COL_GAP,
    y: row * ROW_GAP,
  };
}

export function TraceGraph({
  events,
  visibleCount,
  selectedSeq,
  onSelect,
}: {
  events: TraceEvent[];
  visibleCount: number;
  selectedSeq: number | null;
  onSelect: (event: TraceEvent) => void;
}) {
  const visible = useMemo(
    () => events.slice(0, visibleCount),
    [events, visibleCount],
  );

  const { nodes, edges } = useMemo(() => {
    const nodes: Node[] = visible.map((e, index) => {
      const selected = selectedSeq === e.seq;
      return {
        id: `e-${e.seq}`,
        position: gridPosition(index),
        selected,
        data: {
          event: e,
          label: (
            <div className="w-full px-3 py-2.5 text-left">
              <div className="truncate text-[10px] leading-4 text-ink-muted">
                {e.node_name}
              </div>
              <div className="mt-0.5 flex items-baseline justify-between gap-2">
                <span className="text-[12px] font-semibold leading-5">
                  {e.event_type}
                </span>
                <span className="shrink-0 font-mono text-[10px] text-ink-muted">
                  step {e.step_id}
                </span>
              </div>
              <div className="mt-1 line-clamp-2 text-[11px] leading-4 text-ink-muted">
                {e.content}
              </div>
            </div>
          ),
        },
        style: {
          width: 190,
          borderRadius: 6,
          background: '#ffffff',
          border: selected
            ? '2px solid #15171a'
            : e.status === 'error'
              ? '1px solid #b42318'
              : '1px solid #d8dde4',
          boxShadow: 'none',
          color: '#15171a',
        },
      };
    });

    const bySeq = new Map(visible.map((e) => [e.seq, e]));
    const edges: Edge[] = [];

    visible.forEach((e, i) => {
      if (i === 0) return;
      // 有 parent_seq 就连到指定父节点（并行/工具返回），否则链到上一条。
      const parent = e.parent_seq ? bySeq.get(e.parent_seq) : visible[i - 1];
      if (!parent) return;

      edges.push({
        id: `edge-${parent.seq}-${e.seq}`,
        source: `e-${parent.seq}`,
        target: `e-${e.seq}`,
        animated: e.status === 'error',
        markerEnd: { type: MarkerType.ArrowClosed },
        style: { stroke: e.status === 'error' ? '#b42318' : '#aab4c0' },
      });
    });

    return { nodes, edges };
  }, [visible, selectedSeq]);

  return (
    <ReactFlow
      nodes={nodes}
      edges={edges}
      fitView
      fitViewOptions={{ padding: 0.2, maxZoom: 1 }}
      proOptions={{ hideAttribution: true }}
      onNodeClick={(_, node) =>
        onSelect((node.data as { event: TraceEvent }).event)
      }
    >
      <Controls />
    </ReactFlow>
  );
}
