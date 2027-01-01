// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { Cpu, FilePlus2, Play } from 'lucide-react';
import { getErrorMessage } from '../../api/client';
import { enterpriseApi, type HostAnalysisResult } from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import type { ToastNotice } from '../ToastBanner';
import { t } from '../../i18n/i18n';

type AnalyzerProtocol = 'snmp' | 'winrm';

function isAnalyzerProtocol(value: string): value is AnalyzerProtocol {
  return value === 'snmp' || value === 'winrm';
}

export const HostAnalyzerPanel: React.FC<{
  onNotice: (notice: ToastNotice | null) => void;
}> = ({ onNotice }) => {
  const qc = useQueryClient();
  const [hostName, setHostName] = useState('');
  const [address, setAddress] = useState('');
  const [protocol, setProtocol] = useState<AnalyzerProtocol>('snmp');
  const [community, setCommunity] = useState('public');
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [analysis, setAnalysis] = useState<HostAnalysisResult | null>(null);

  const analyzeHostMutation = useMutation({
    mutationFn: () =>
      enterpriseApi.analyzeSingleHost({
        host_name: hostName.trim() || undefined,
        address: address.trim(),
        protocol,
        community: protocol === 'snmp' ? community.trim() || 'public' : undefined,
        username: protocol === 'winrm' ? username.trim() : undefined,
        password: protocol === 'winrm' ? password : undefined,
      }),
    onSuccess: (res) => {
      setAnalysis(res);
      onNotice(null);
    },
    onError: (err) => {
      setAnalysis(null);
      onNotice({ kind: 'error', message: getErrorMessage(err, t('Host analysis failed')) });
    },
  });

  const stageAnalysisMutation = useMutation({
    mutationFn: async () => {
      if (!analysis) throw new Error(t('Run host analysis first'));
      return enterpriseApi.createConfigDraft({
        title: t('Analyzed host {name} ({protocol})', { name: analysis.host_name, protocol: analysis.protocol.toUpperCase() }),
        changes: [
          {
            path: `analyzed-${analysis.host_name}.cfg`,
            action: 'upsert',
            content: analysis.generated_cfg,
            summary: `Host analyzer (${analysis.detected_os})`,
          },
        ],
      });
    },
    onSuccess: (draft) => {
      onNotice({
        kind: 'success',
        message: t('Staged draft {id} — open Config → Change Drafts to validate & apply.', { id: draft.id }),
      });
      void qc.invalidateQueries({ queryKey: queryKeys.configDrafts });
    },
    onError: (err) => {
      onNotice({ kind: 'error', message: getErrorMessage(err, t('Draft staging failed')) });
    },
  });

  return (
    <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-4">
      <div>
        <h2 className="inline-flex items-center gap-2 text-base font-semibold">
          <Cpu className="h-4 w-4 text-sky-500" aria-hidden="true" />
          {t('Host Analyzer (SNMPv2c / WinRM)')}
        </h2>
        <p className="text-xs text-slate-600 dark:text-slate-400">
          {t('Inspect a single server or network device to detect OS, disks, services, interfaces, and recommended packs.')}
        </p>
      </div>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-5 text-xs">
        <input
          type="text"
          value={hostName}
          onChange={(e) => setHostName(e.target.value)}
          placeholder={t('Host name (optional)')}
          aria-label={t('Analyzer host name')}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 font-mono"
        />
        <input
          type="text"
          value={address}
          onChange={(e) => setAddress(e.target.value)}
          placeholder={t('IP / FQDN or WinRM URL')}
          aria-label={t('Analyzer address')}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 font-mono"
        />
        <select
          aria-label={t('Analyzer protocol')}
          value={protocol}
          onChange={(e) => {
            if (isAnalyzerProtocol(e.target.value)) {
              setProtocol(e.target.value);
            }
          }}
          className="rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 py-1.5"
        >
          <option value="snmp">SNMPv2c</option>
          <option value="winrm">{t('WinRM (Windows WMI)')}</option>
        </select>
        {protocol === 'snmp' ? (
          <input
            type="text"
            value={community}
            onChange={(e) => setCommunity(e.target.value)}
            placeholder={t('SNMP community')}
            aria-label={t('SNMP community')}
            className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 font-mono"
          />
        ) : (
          <div className="grid grid-cols-2 gap-2">
            <input
              type="text"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              placeholder={t('WinRM user')}
              aria-label={t('WinRM username')}
              className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2 py-1.5 font-mono"
            />
            <input
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder={t('Password')}
              aria-label={t('WinRM password')}
              className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2 py-1.5 font-mono"
            />
          </div>
        )}
        <button
          type="button"
          disabled={analyzeHostMutation.isPending || !address.trim()}
          onClick={() => analyzeHostMutation.mutate()}
          className="inline-flex items-center justify-center gap-1.5 rounded-lg bg-sky-700 px-3 py-1.5 font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
        >
          <Play className="h-3.5 w-3.5" aria-hidden="true" />
          {t('Analyze Host')}
        </button>
      </div>

      {analysis && (
        <div className="space-y-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-950/60 p-4 text-xs">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="font-mono">
              <span className="font-bold">{analysis.host_name}</span>{' '}· OS: {analysis.detected_os} ·{' '}
              {t('Packs:')}{' '}
              <span className="text-sky-700 dark:text-sky-400">
                {analysis.suggested_packs.join(', ') || t('none')}
              </span>
            </div>
            <button
              type="button"
              disabled={stageAnalysisMutation.isPending}
              onClick={() => stageAnalysisMutation.mutate()}
              className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-700 px-3 py-1.5 font-semibold text-white hover:bg-emerald-800"
            >
              <FilePlus2 className="h-3.5 w-3.5" aria-hidden="true" />
              {t('Stage into Draft')}
            </button>
          </div>
          <div className="grid grid-cols-1 gap-2 sm:grid-cols-3 font-mono text-[11px]">
            <div>
              <div className="text-slate-600 dark:text-slate-400 uppercase">
                {t('Disks ({count})', { count: analysis.discovered_disks.length })}
              </div>
              <div>{analysis.discovered_disks.join(', ') || '—'}</div>
            </div>
            <div>
              <div className="text-slate-600 dark:text-slate-400 uppercase">
                {t('Services ({count})', { count: analysis.discovered_services.length })}
              </div>
              <div>{analysis.discovered_services.join(', ') || '—'}</div>
            </div>
            <div>
              <div className="text-slate-600 dark:text-slate-400 uppercase">
                {t('Interfaces ({count})', { count: analysis.interfaces.length })}
              </div>
              <div>{analysis.interfaces.join(', ') || '—'}</div>
            </div>
          </div>
          <pre tabIndex={0} className="overflow-x-auto rounded-lg bg-slate-950 p-3 font-mono text-[11px] text-slate-200">
            {analysis.generated_cfg}
          </pre>
        </div>
      )}
    </div>
  );
};
