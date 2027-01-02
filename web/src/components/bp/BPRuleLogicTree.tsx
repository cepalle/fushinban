// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useMemo } from 'react';
import { GitBranch, RotateCcw, SlidersHorizontal } from 'lucide-react';
import { InspectLink } from '../inspector/InspectLink';
import { inspectObject } from '../inspector/inspectTarget';
import { StateBadge } from '../StateBadge';
import {
  countActiveOverrides,
  evaluateBPRuleTree,
  parseBPRule,
  type BPOverrideState,
  type BPRuleDependencyInput,
  type BPRuleResolvedRefs,
  type BPServiceState,
  type EvaluatedBPNode,
} from '../../utils/bpRuleTree';
import { assertNever } from '../../utils/assertNever';
import { t } from '../../i18n/i18n';

interface BPRuleLogicTreeProps {
  readonly expression: string;
  readonly dependencies: readonly BPRuleDependencyInput[];
  readonly resolvedRefs?: BPRuleResolvedRefs;
  readonly boundHost?: string;
  readonly overrides: Readonly<Record<string, BPOverrideState>>;
  readonly onToggleOverride: (leafKey: string) => void;
  readonly onResetOverrides: () => void;
}

function connectorColor(state: BPServiceState, simulated: boolean): string {
  if (simulated) return 'border-amber-500/70 dark:border-amber-400/70';
  switch (state) {
    case 'OK':
      return 'border-emerald-500/40 dark:border-emerald-500/35';
    case 'WARNING':
      return 'border-amber-500/50 dark:border-amber-400/45';
    case 'CRITICAL':
      return 'border-rose-500/55 dark:border-rose-400/50';
    case 'UNKNOWN':
      return 'border-violet-500/45 dark:border-violet-400/40';
    default:
      return assertNever(state, 'BPServiceState');
  }
}

function gatePillStyle(kind: 'and' | 'or' | 'not' | 'threshold'): string {
  switch (kind) {
    case 'and':
      return 'border-sky-500/40 bg-sky-500/10 text-sky-800 dark:text-sky-300';
    case 'or':
      return 'border-indigo-500/40 bg-indigo-500/10 text-indigo-800 dark:text-indigo-300';
    case 'not':
      return 'border-rose-500/40 bg-rose-500/10 text-rose-800 dark:text-rose-300';
    case 'threshold':
      return 'border-amber-500/40 bg-amber-500/10 text-amber-800 dark:text-amber-300';
    default:
      return assertNever(kind, 'GateKind');
  }
}

const TreeBranch: React.FC<{
  readonly node: EvaluatedBPNode;
  readonly depth: number;
  readonly onToggleOverride: (leafKey: string) => void;
}> = ({ node, depth, onToggleOverride }) => {
  if (node.kind === 'leaf') {
    const isSimulated = node.override !== undefined;
    return (
      <div
        data-testid={`bp-leaf-${node.id}`}
        data-simulated={isSimulated ? 'true' : undefined}
        className={`flex flex-wrap items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5 text-xs transition-colors ${
          isSimulated
            ? 'border-amber-500/50 bg-amber-500/10 dark:border-amber-400/50 dark:bg-amber-500/10'
            : 'border-slate-200 bg-white dark:border-slate-800 dark:bg-slate-900/80'
        }`}
      >
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          {node.isConcrete ? (
            <InspectLink
              target={inspectObject(node.hostName, node.serviceDesc)}
              className="truncate font-mono text-xs font-semibold text-sky-700 hover:underline dark:text-sky-400"
            >
              {node.label}
            </InspectLink>
          ) : (
            <span className="truncate font-mono text-xs font-semibold text-slate-700 dark:text-slate-300">
              {node.label}
            </span>
          )}
          {!node.matchedLive && !isSimulated && (
            <span className="rounded bg-slate-200/80 px-1.5 py-0.5 text-[10px] text-slate-600 dark:bg-slate-800 dark:text-slate-400">
              {t('Unmatched')}
            </span>
          )}
        </div>

        <div className="flex shrink-0 items-center gap-1.5">
          <StateBadge state={node.state} />
          <button
            type="button"
            onClick={() => onToggleOverride(node.leafKey)}
            aria-label={t('Simulate state for {target}', { target: node.label })}
            title={t('Click to cycle What-If state (LIVE → CRITICAL → WARNING → OK)')}
            className={`inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-mono text-[10px] font-semibold transition-colors ${
              isSimulated
                ? 'border-amber-500/60 bg-amber-500/20 text-amber-900 hover:bg-amber-500/30 dark:text-amber-200'
                : 'border-slate-300 bg-slate-50 text-slate-600 hover:border-sky-500/50 hover:text-sky-700 dark:border-slate-700 dark:bg-slate-950 dark:text-slate-300 dark:hover:text-sky-300'
            }`}
          >
            {isSimulated ? t('Simulated') : 'LIVE'}
          </button>
        </div>
      </div>
    );
  }

  return (
    <div
      data-testid={`bp-gate-${node.id}`}
      data-gate-kind={node.kind}
      className="space-y-1.5"
    >
      <div
        className={`flex flex-wrap items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5 text-xs ${
          node.simulated
            ? 'border-amber-500/40 bg-amber-500/5 dark:border-amber-400/40'
            : 'border-slate-200 bg-slate-50/90 dark:border-slate-800 dark:bg-slate-950/60'
        }`}
      >
        <div className="flex flex-wrap items-center gap-2">
          <span
            className={`inline-flex items-center rounded border px-1.5 py-0.5 font-mono text-[10px] font-bold tracking-wide ${gatePillStyle(
              node.kind,
            )}`}
          >
            {node.gateLabel}
          </span>
          <span className="font-mono text-[11px] text-slate-600 tabular-nums dark:text-slate-400">
            {node.okCount} / {node.totalCount} OK
          </span>
          {node.simulated && (
            <span className="rounded-full bg-amber-500/20 px-1.5 py-0.5 text-[10px] font-semibold text-amber-800 dark:text-amber-300">
              {t('Simulated')}
            </span>
          )}
        </div>
        <StateBadge state={node.state} />
      </div>

      {node.children.length > 0 && (
        <div
          className={`ml-3 space-y-1.5 border-l-2 pl-3 ${connectorColor(
            node.state,
            node.simulated,
          )}`}
        >
          {node.children.map((child) => (
            <TreeBranch
              key={child.id}
              node={child}
              depth={depth + 1}
              onToggleOverride={onToggleOverride}
            />
          ))}
        </div>
      )}
    </div>
  );
};

/**
 * Interactive visual Logic Gate Tree & What-If outage simulator for Shinken/Nagios `bp_rule`
 * expressions. Recomputes gate states and quorum counts locally with zero backend side effects.
 */
export const BPRuleLogicTree: React.FC<BPRuleLogicTreeProps> = ({
  expression,
  dependencies,
  resolvedRefs,
  boundHost = '',
  overrides,
  onToggleOverride,
  onResetOverrides,
}) => {
  const parsed = useMemo(() => parseBPRule(expression), [expression]);
  const evaluated = useMemo(
    () =>
      parsed.ok
        ? evaluateBPRuleTree(parsed.root, dependencies, overrides, boundHost, resolvedRefs)
        : null,
    [parsed, dependencies, overrides, boundHost, resolvedRefs],
  );

  const overrideCount = countActiveOverrides(overrides);

  return (
    <div
      data-testid="bp-rule-logic-tree"
      className="space-y-3 rounded-xl border border-slate-200 bg-slate-50/70 p-3 dark:border-slate-800 dark:bg-slate-950/50"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <span className="inline-flex items-center gap-1.5 text-[11px] font-semibold uppercase tracking-wider text-slate-600 dark:text-slate-400">
            <GitBranch className="h-3.5 w-3.5 text-sky-500" aria-hidden="true" />
            {t('Visual Logic Tree & What-If Simulator')}
          </span>
          {evaluated && overrideCount > 0 && (
            <span
              data-testid="bp-simulated-badge"
              className="inline-flex items-center gap-1 rounded-full border border-amber-500/50 bg-amber-500/15 px-2 py-0.5 text-[10px] font-semibold text-amber-800 dark:text-amber-300"
            >
              <SlidersHorizontal className="h-3 w-3" aria-hidden="true" />
              {t('Simulated')} ({overrideCount})
            </span>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {evaluated && (
            <div className="flex items-center gap-1.5 text-[11px]">
              <span className="text-slate-500 dark:text-slate-400">{t('Result')}:</span>
              <span data-testid="bp-tree-root-state">
                <StateBadge state={evaluated.state} />
              </span>
              {overrideCount > 0 && evaluated.state !== evaluated.liveState && (
                <span className="font-mono text-[10px] text-slate-500 dark:text-slate-400">
                  ({t('Live')}: {evaluated.liveState})
                </span>
              )}
            </div>
          )}
          {overrideCount > 0 && (
            <button
              type="button"
              onClick={onResetOverrides}
              className="inline-flex items-center gap-1 rounded-md border border-amber-500/40 bg-amber-500/10 px-2 py-0.5 text-[11px] font-medium text-amber-800 hover:bg-amber-500/20 dark:text-amber-300"
            >
              <RotateCcw className="h-3 w-3" aria-hidden="true" />
              {t('Reset simulation')}
            </button>
          )}
        </div>
      </div>

      <p className="text-[11px] text-slate-600 dark:text-slate-400">
        {t('Click any leaf override toggle to test failover quorum locally (LIVE → CRITICAL → WARNING → OK).')}
      </p>

      {evaluated ? (
        <TreeBranch node={evaluated} depth={0} onToggleOverride={onToggleOverride} />
      ) : (
        <div className="space-y-2 rounded-lg border border-amber-500/30 bg-amber-500/10 p-2.5 text-xs text-amber-900 dark:text-amber-200">
          <p>{t('Unable to render visual tree for this expression.')}</p>
          {dependencies.length > 0 && (
            <div className="flex flex-wrap gap-1.5">
              {dependencies.map((dep) => {
                const key = dep.service_desc
                  ? `${dep.host_name}/${dep.service_desc}`
                  : dep.host_name;
                return (
                  <span
                    key={key}
                    className="inline-flex items-center gap-1.5 rounded-md border border-slate-200 bg-white px-2 py-0.5 dark:border-slate-700 dark:bg-slate-900"
                  >
                    <InspectLink
                      target={inspectObject(dep.host_name, dep.service_desc)}
                      className="font-mono text-[11px] text-sky-700 hover:underline dark:text-sky-400"
                    >
                      {dep.service_desc ? `${dep.host_name} / ${dep.service_desc}` : dep.host_name}
                    </InspectLink>
                    <StateBadge state={dep.state} />
                  </span>
                );
              })}
            </div>
          )}
        </div>
      )}
    </div>
  );
};
