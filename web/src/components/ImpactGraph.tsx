// SPDX-License-Identifier: AGPL-3.0-or-later

import React, { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import type { ImpactGraphData } from '../api/types';

function nodeColor(state: string, isProblem: boolean): string {
  if (isProblem) return '#f43f5e';
  switch (state.toUpperCase()) {
    case 'UP':
    case 'OK':
      return '#10b981';
    case 'WARNING':
      return '#f59e0b';
    case 'DOWN':
    case 'CRITICAL':
      return '#f43f5e';
    case 'UNREACHABLE':
    case 'UNKNOWN':
      return '#8b5cf6';
    default:
      return '#64748b';
  }
}

export const ImpactGraph: React.FC<{ data: ImpactGraphData }> = ({ data }) => {
  const navigate = useNavigate();
  const [hovered, setHovered] = useState<string | null>(null);

  const layout = useMemo(() => {
    const col0 = data.nodes.filter((n) => n.object_type === 'host' && !data.edges.some((e) => e.kind === 'parent' && e.to === n.id));
    const col1 = data.nodes.filter((n) => n.object_type === 'host' && !col0.includes(n));
    const col2 = data.nodes.filter((n) => n.object_type === 'service' && !n.is_bp_rule);
    const col3 = data.nodes.filter((n) => n.object_type === 'service' && n.is_bp_rule);
    const columns = [
      { title: 'Core Hosts', nodes: col0, x: 40 },
      { title: 'Child Hosts', nodes: col1, x: 265 },
      { title: 'Services', nodes: col2, x: 495 },
      { title: 'BP Rules', nodes: col3, x: 750 },
    ];
    const positions = new Map<string, { x: number; y: number; w: number; h: number }>();
    const w = 185;
    const h = 42;
    let maxH = 380;
    for (const col of columns) {
      col.nodes.sort((a, b) => b.effective_business_impact - a.effective_business_impact || a.label.localeCompare(b.label));
      col.nodes.forEach((n, idx) => {
        const y = 52 + idx * 58;
        positions.set(n.id, { x: col.x, y, w, h });
        if (y + h + 40 > maxH) maxH = y + h + 40;
      });
    }
    return { columns, positions, height: maxH, width: 970 };
  }, [data]);

  const relatedEdges = useMemo(() => {
    if (!hovered) return new Set<string>();
    const s = new Set<string>();
    for (const e of data.edges) {
      if (e.from === hovered || e.to === hovered) {
        s.add(e.from);
        s.add(e.to);
      }
    }
    s.add(hovered);
    return s;
  }, [data.edges, hovered]);

  return (
    <div className="overflow-x-auto rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/70 p-3">
      <svg viewBox={`0 0 ${layout.width} ${layout.height}`} className="w-full min-w-[820px] h-auto">
        {layout.columns.map((col) => (
          <text key={col.title} x={col.x} y={28} className="fill-slate-500 dark:fill-slate-400 text-[11px] font-semibold uppercase tracking-wider">
            {col.title} ({col.nodes.length})
          </text>
        ))}

        {data.edges.map((e, idx) => {
          const from = layout.positions.get(e.from);
          const to = layout.positions.get(e.to);
          if (!from || !to) return null;
          const highlighted = hovered !== null && (e.from === hovered || e.to === hovered);
          const dimmed = hovered !== null && !highlighted;
          const x1 = from.x + from.w;
          const y1 = from.y + from.h / 2;
          const x2 = to.x;
          const y2 = to.y + to.h / 2;
          const cx = (x1 + x2) / 2;
          const stroke = e.kind === 'bp_rule' ? '#38bdf8' : e.kind === 'parent' ? '#f59e0b' : '#475569';
          return (
            <path
              key={`${e.from}-${e.to}-${idx}`}
              d={`M${x1},${y1} C${cx},${y1} ${cx},${y2} ${x2},${y2}`}
              fill="none"
              stroke={highlighted ? '#f43f5e' : stroke}
              strokeWidth={highlighted ? 2.4 : e.kind === 'bp_rule' ? 1.8 : 1.1}
              strokeOpacity={dimmed ? 0.12 : highlighted ? 0.95 : 0.45}
              strokeDasharray={e.kind === 'service_dependency' ? '4 3' : undefined}
            />
          );
        })}

        {data.nodes.map((n) => {
          const pos = layout.positions.get(n.id);
          if (!pos) return null;
          const color = nodeColor(n.state, n.is_problem);
          const dimmed = hovered !== null && !relatedEdges.has(n.id);
          return (
            <g
              key={n.id}
              transform={`translate(${pos.x},${pos.y})`}
              className="cursor-pointer transition-opacity"
              opacity={dimmed ? 0.25 : 1}
              onMouseEnter={() => setHovered(n.id)}
              onMouseLeave={() => setHovered(null)}
              onClick={() =>
                n.object_type === 'host'
                  ? navigate(`/hosts/${encodeURIComponent(n.host_name)}`)
                  : navigate(`/services/${encodeURIComponent(n.host_name)}/${encodeURIComponent(n.service_desc || '')}`)
              }
            >
              <rect
                width={pos.w}
                height={pos.h}
                rx={8}
                fill="#0f172a"
                stroke={color}
                strokeWidth={n.is_problem ? 2.2 : 1.2}
              />
              <circle cx={12} cy={21} r={4} fill={color} />
              <text x={24} y={18} className="fill-slate-100 text-[11px] font-semibold">
                {n.label.length > 21 ? `${n.label.slice(0, 20)}…` : n.label}
              </text>
              <text x={24} y={32} className="fill-slate-400 text-[9.5px] font-mono">
                {n.is_problem ? 'ROOT' : n.is_impact ? 'IMPACT' : n.is_bp_rule ? 'BP' : n.state} · BI {n.effective_business_impact}
              </text>
            </g>
          );
        })}
      </svg>
    </div>
  );
};
