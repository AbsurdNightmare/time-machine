'use client';

import { useState, useCallback } from 'react';
import ReactFlow, { Background, Controls, Node, Edge, MarkerType } from 'reactflow';
import 'reactflow/dist/style.css';

type TraceEvent = {
  step_id: number;
  node_name: string;
  event_type: string;
  content: string;
  timestamp: number;
};

export default function Home() {
  const [input, setInput] = useState('');
  const [isRunning, setIsRunning] = useState(false);
  
  const [allEvents, setAllEvents] = useState<TraceEvent[]>([]);
  const [currentStep, setCurrentStep] = useState(0);
  const [selectedEvent, setSelectedEvent] = useState<TraceEvent | null>(null);

  const [isForking, setIsForking] = useState(false);
  const [forkContent, setForkContent] = useState('');

  const visibleEvents = allEvents.slice(0, currentStep);
  
  const nodes: Node[] = visibleEvents.map((evt) => {
    const isForkNode = evt.node_name.includes("(Forked)") || evt.node_name.includes("(Re-");
    
    return {
      // 加上时间戳前缀，绝对防止 ID 重复
      id: `node-${evt.timestamp}-${evt.node_name}`,
      position: { 
        x: evt.step_id * 250, 
        // Fork 节点往右下角错开，避免和原节点重叠
        y: isForkNode ? 350 : (evt.event_type === 'thought' ? 200 : 100) 
      },
      data: { 
        label: (
          <div className="text-center">
            <div className="font-bold text-sm">{evt.node_name}</div>
            <div className="text-xs text-gray-500">{evt.event_type}</div>
          </div>
        ),
        event: evt 
      },
      style: {
        background: isForkNode ? '#fdf4ff' : (evt.event_type === 'action' ? '#e0f2fe' : '#ffffff'),
        border: isForkNode ? '2px solid #d946ef' : (evt.event_type === 'action' ? '2px solid #38bdf8' : '1px solid #e5e7eb'),
        borderRadius: '8px',
        width: 150,
        boxShadow: isForkNode ? '0 4px 6px -1px rgba(217, 70, 239, 0.2)' : 'none',
      }
    };
  });

  const edges: Edge[] = visibleEvents.slice(1).map((evt, index) => {
    const prevEvt = visibleEvents[index];
    const isFork = evt.node_name.includes("(Forked)");
    return {
      id: `edge-${prevEvt.timestamp}-${evt.timestamp}`,
      source: `node-${prevEvt.timestamp}-${prevEvt.node_name}`,
      target: `node-${evt.timestamp}-${evt.node_name}`,
      animated: index === visibleEvents.length - 2,
      markerEnd: { type: MarkerType.ArrowClosed },
      style: { stroke: isFork ? '#d946ef' : '#b1b1b7' }
    };
  });

  const onNodeClick = useCallback((event: React.MouseEvent, node: Node) => {
    setSelectedEvent(node.data.event);
    setForkContent(node.data.event.content); 
  }, []);

  const runAgent = async () => {
    if (!input.trim() || isRunning) return;
    setIsRunning(true); setAllEvents([]); setCurrentStep(0); setSelectedEvent(null);

    try {
      const response = await fetch('http://localhost:8888/api/run', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ query: input }),
      });
      await processStream(response);
    } catch (err) { console.error(err); } finally { setIsRunning(false); }
  };

  const handleFork = async () => {
    if (!selectedEvent || isForking) return;
    setIsForking(true);
    
    const forkStep = selectedEvent.step_id;
    // 截断当前画布
    setAllEvents(allEvents.slice(0, forkStep));
    setCurrentStep(forkStep);

    try {
      const response = await fetch('http://localhost:8888/api/fork', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, 
        body: JSON.stringify({ fork_from_step: forkStep, new_content: forkContent })
      });
      await processStream(response);
    } catch (err) { console.error(err); } finally { setIsForking(false); }
  };

  const processStream = async (response: Response) => {
    if (!response.body) return;
    const reader = response.body.getReader();
    const decoder = new TextDecoder('utf-8');
    let buffer = '';

    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true });
      const parts = buffer.split('\n\n');
      buffer = parts.pop() || '';

      for (const part of parts) {
        if (part.startsWith('data: ')) {
          const dataStr = part.replace('data: ', '');
          if (!dataStr) continue;
          const parsed = JSON.parse(dataStr);
          if (parsed.type === 'init') continue;

          setAllEvents(prev => {
            const newEvents = [...prev, parsed];
            setTimeout(() => setCurrentStep(newEvents.length), 0);
            return newEvents;
          });
        }
      }
    }
  };

  return (
    <div className="flex h-screen w-screen bg-gray-50">
      <div className="w-96 bg-white border-r p-6 flex flex-col gap-4 z-10 shadow-lg overflow-y-auto">
        <h1 className="text-2xl font-bold">⏳ Time Machine</h1>
        
        {/* 👇 补上你的输入框！ */}
        <div>
          <label className="block text-sm font-medium mb-1">输入任务</label>
          <input
            className="w-full border p-2 rounded"
            value={input}
            onChange={(e) => setInput(e.target.value)}
            placeholder="例如：查一下服务器故障..."
          />
        </div>

        <button onClick={runAgent} disabled={isRunning || isForking} className="bg-blue-600 text-white py-2 rounded">
          {isRunning ? '执行中...' : '▶ 启动全新任务'}
        </button>

        <hr className="my-2" />

        <h2 className="font-bold text-lg">节点详情</h2>
        {selectedEvent ? (
          <div className="bg-gray-100 p-4 rounded text-sm space-y-3">
            <p><strong>Node:</strong> {selectedEvent.node_name}</p>
            <p><strong>原内容:</strong></p>
            <p className="bg-white p-2 rounded border">{selectedEvent.content}</p>
            
            <div className="pt-3 border-t border-gray-300">
              <label className="block text-fuchsia-600 font-bold mb-1">🔮 修改并创建分支 (Fork)</label>
              <textarea
                className="w-full border-fuchsia-300 border p-2 rounded text-xs h-20 mb-2"
                value={forkContent}
                onChange={(e) => setForkContent(e.target.value)}
                placeholder="在这里注入干预信息..."
              />
              <button 
                onClick={handleFork} disabled={isForking}
                className="w-full bg-fuchsia-600 text-white py-1 rounded hover:bg-fuchsia-700 disabled:bg-gray-400"
              >
                {isForking ? '生成分支中...' : '🚀 从此刻分叉重跑'}
              </button>
            </div>
          </div>
        ) : (
          <p className="text-gray-400 text-sm">点击图上的节点开始调试</p>
        )}
      </div>

      <div className="flex-1 flex flex-col h-full relative">
        <div className="flex-1">
          <ReactFlow nodes={nodes} edges={edges} onNodeClick={onNodeClick} fitView>
            <Background color="#ccc" gap={16} />
            <Controls />
          </ReactFlow>
        </div>
        
        <div className="h-24 bg-white border-t p-6 flex flex-col justify-center z-10">
          <input
            type="range" min={0} max={allEvents.length} value={currentStep}
            onChange={(e) => setCurrentStep(Number(e.target.value))}
            className="w-full h-2 bg-gray-200 rounded-lg appearance-none cursor-pointer accent-fuchsia-600"
          />
        </div>
      </div>
    </div>
  );
}