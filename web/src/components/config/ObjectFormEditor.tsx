// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useRef, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Eye, FileDiff, Layers, Plus, Search, Sparkles } from 'lucide-react';
import {
  enterpriseApi,
  type ObjectProvenance,
  type RenderBlockResponse,
} from '../../api/enterprise';
import type { AuthUser } from '../../api/types';
import { ToastBanner, type ToastNotice } from '../ToastBanner';

const OBJECT_TYPES = [
  { id: 'host', label: 'Host', defaultPath: 'hosts.cfg' },
  { id: 'service', label: 'Service', defaultPath: 'services.cfg' },
  { id: 'template', label: 'Template (register 0)', defaultPath: 'templates.cfg' },
  { id: 'hostgroup', label: 'Host Group', defaultPath: 'hostgroups.cfg' },
  { id: 'contact', label: 'Contact', defaultPath: 'contacts.cfg' },
] as const;

export const ObjectFormEditor: React.FC<{
  user?: AuthUser;
  onDraftCreated?: (draftId: string) => void;
}> = ({ user, onDraftCreated }) => {
  const qc = useQueryClient();
  const isAdmin = user === undefined ? true : user.role === 'admin';
  const canEditConfig =
    user === undefined ? true : user.role === 'admin' || user.can_manage_config === true;
  const [objectType, setObjectType] = useState<string>('host');
  const [targetPath, setTargetPath] = useState('hosts.cfg');
  const [fields, setFields] = useState<Record<string, string>>({});
  const [draftTitle, setDraftTitle] = useState('');
  const [rendered, setRendered] = useState<RenderBlockResponse | null>(null);
  const [provName, setProvName] = useState('');
  const [provHost, setProvHost] = useState('');
  const [provenance, setProvenance] = useState<ObjectProvenance | null>(null);
  const [bulkTargets, setBulkTargets] = useState('');
  const [bulkKey, setBulkKey] = useState('fushinban_sla_target');
  const [bulkVal, setBulkVal] = useState('99.9');
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  // A preview is only good for what it was made from, because the draft takes its content. The
  // version tells that the form changed while the preview was on its way.
  const formVersion = useRef(0);
  const forgetPreview = () => {
    formVersion.current += 1;
    setRendered(null);
  };

  const schemaQuery = useQuery({
    queryKey: ['config-object-schema'],
    queryFn: () => enterpriseApi.configObjectSchema(),
    enabled: canEditConfig,
  });

  const activeSchema = schemaQuery.data?.schemas[objectType] ?? [];
  const templateSuggestions =
    objectType === 'service'
      ? (schemaQuery.data?.templates.service ?? [])
      : objectType === 'contact'
        ? (schemaQuery.data?.templates.contact ?? [])
        : (schemaQuery.data?.templates.host ?? []);

  const renderMutation = useMutation({
    mutationFn: async () => {
      const version = formVersion.current;
      const cfgType = objectType === 'template' ? 'host' : objectType;
      const directives: Record<string, string> = {};
      for (const [k, v] of Object.entries(fields)) {
        if (v.trim()) directives[k] = v.trim();
      }
      if (objectType === 'template' && !directives.register) {
        directives.register = '0';
      }
      const preview = await enterpriseApi.renderConfigBlock({
        path: targetPath.trim() || 'hosts.cfg',
        action: 'upsert',
        object_type: cfgType,
        name: directives.host_name || directives.name || directives.hostgroup_name || directives.contact_name || '',
        host_name: directives.host_name || '',
        service_description: directives.service_description || '',
        directives,
      });
      if (formVersion.current === version) setRendered(preview);
      return preview;
    },
    onSuccess: () => setNotice(null),
    onError: (err) => {
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Render preview failed' });
    },
  });

  const stageDraftMutation = useMutation({
    mutationFn: async () => {
      const preview = rendered ?? (await renderMutation.mutateAsync());
      const objLabel =
        fields.host_name || fields.service_description || fields.name || fields.hostgroup_name || fields.contact_name || objectType;
      return enterpriseApi.createConfigDraft({
        title: draftTitle.trim() || `${preview.matched ? 'Update' : 'Add'} ${objectType} ${objLabel}`,
        changes: [
          {
            path: preview.path,
            action: 'upsert',
            content: preview.content,
            previous_content: preview.previous_content,
            expected_sha256: preview.expected_sha256,
            summary: `Form edit ${objectType} ${objLabel}`,
          },
        ],
      });
    },
    onSuccess: (draft) => {
      setNotice({ kind: 'success', message: `Staged draft "${draft.title}" (${draft.id}).` });
      void qc.invalidateQueries({ queryKey: ['config-drafts'] });
      onDraftCreated?.(draft.id);
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Failed to stage draft' });
    },
  });

  const provMutation = useMutation({
    mutationFn: () =>
      enterpriseApi.configProvenance({
        type: objectType === 'service' ? 'service' : 'host',
        name: objectType === 'service' ? undefined : provName.trim(),
        host: objectType === 'service' ? provHost.trim() : undefined,
        service: objectType === 'service' ? provName.trim() : undefined,
      }),
    onSuccess: (p) => {
      setProvenance(p);
      forgetPreview();
      setTargetPath(p.file);
      const localFields: Record<string, string> = {};
      for (const f of p.fields) {
        if (f.source_type === 'local') localFields[f.key] = f.value;
      }
      setFields(localFields);
      setNotice(null);
    },
    onError: (err) => {
      setProvenance(null);
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Object not found' });
    },
  });

  const bulkMutation = useMutation({
    mutationFn: () => {
      const targets = bulkTargets
        .split(/\r?\n|,/)
        .map((s) => s.trim())
        .filter(Boolean)
        .map((name) => ({ name }));
      return enterpriseApi.createBulkConfigDraft({
        title: `Bulk set ${bulkKey.trim()}=${bulkVal.trim()} on ${targets.length} host(s)`,
        object_type: 'host',
        targets,
        set_directives: { [bulkKey.trim()]: bulkVal.trim() },
      });
    },
    onSuccess: (draft) => {
      setBulkTargets('');
      setNotice({ kind: 'success', message: `Bulk draft "${draft.title}" created.` });
      void qc.invalidateQueries({ queryKey: ['config-drafts'] });
      onDraftCreated?.(draft.id);
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: err instanceof Error ? err.message : 'Bulk draft failed' });
    },
  });

  const editFields = (update: (prev: Record<string, string>) => Record<string, string>) => {
    forgetPreview();
    setFields(update);
  };

  const appendTemplate = (tpl: string) => {
    editFields((prev) => {
      const cur = (prev.use ?? '')
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean);
      if (cur.includes(tpl)) return prev;
      return { ...prev, use: [...cur, tpl].join(',') };
    });
  };

  if (!canEditConfig) {
    return (
      <div className="rounded-2xl border border-amber-500/30 bg-amber-500/10 p-6 text-xs text-amber-700 dark:text-amber-300">
        Administrator or delegated config editor access is required to use Structured Object Forms and Bulk Attribute Edit.
      </div>
    );
  }

  return (
    <div className="space-y-5">
      {notice && <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />}
      {!isAdmin && (
        <div className="rounded-xl border border-sky-500/30 bg-sky-500/10 px-4 py-2.5 text-xs text-sky-700 dark:text-sky-300">
          Delegated editor mode — staged drafts are scoped to your assigned contact objects and can be submitted for admin review.
        </div>
      )}

      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-4 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 lg:col-span-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h2 className="text-base font-semibold">Structured Object Form</h2>
              <p className="text-xs text-slate-500">
                Generates surgical .cfg edits while preserving surrounding comments and formatting.
              </p>
            </div>
            <div className="flex flex-wrap gap-1">
              {OBJECT_TYPES.map((ot) => (
                <button
                  key={ot.id}
                  type="button"
                  onClick={() => {
                    setObjectType(ot.id);
                    setTargetPath(ot.defaultPath);
                    setFields(ot.id === 'template' ? { register: '0' } : {});
                    forgetPreview();
                  }}
                  className={`rounded-lg px-2.5 py-1 text-xs font-medium ${
                    objectType === ot.id
                      ? 'bg-sky-600 text-white'
                      : 'border border-slate-300 dark:border-slate-700 text-slate-600 dark:text-slate-300'
                  }`}
                >
                  {ot.label}
                </button>
              ))}
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <label className="space-y-1 text-xs">
              <span className="font-medium text-slate-600 dark:text-slate-300">Target .cfg file</span>
              <input
                type="text"
                value={targetPath}
                onChange={(e) => {
                  forgetPreview();
                  setTargetPath(e.target.value);
                }}
                aria-label="Target config file"
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 font-mono"
              />
            </label>
            <label className="space-y-1 text-xs">
              <span className="font-medium text-slate-600 dark:text-slate-300">Draft title (optional)</span>
              <input
                type="text"
                value={draftTitle}
                onChange={(e) => setDraftTitle(e.target.value)}
                placeholder="e.g. Provision web-03 with SLA"
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5"
              />
            </label>
          </div>

          {templateSuggestions.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
              <span className="text-slate-500 inline-flex items-center gap-1">
                <Layers className="h-3 w-3" aria-hidden="true" /> Available templates:
              </span>
              {templateSuggestions.slice(0, 12).map((tpl) => (
                <button
                  key={tpl}
                  type="button"
                  onClick={() => appendTemplate(tpl)}
                  className="rounded-full border border-sky-500/35 bg-sky-500/10 px-2 py-0.5 font-mono text-sky-700 dark:text-sky-300 hover:bg-sky-500/20"
                >
                  + {tpl}
                </button>
              ))}
            </div>
          )}

          <div className="grid gap-3 sm:grid-cols-2">
            {activeSchema.map((f) => (
              <label key={f.key} className="space-y-1 text-xs">
                <span className="font-medium text-slate-600 dark:text-slate-300">
                  {f.label}
                  {f.required ? <span className="text-rose-500"> *</span> : null}
                </span>
                {f.kind === 'select' && f.options ? (
                  <select
                    aria-label={f.label}
                    value={fields[f.key] ?? ''}
                    onChange={(e) => editFields((prev) => ({ ...prev, [f.key]: e.target.value }))}
                    className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-1.5"
                  >
                    {f.options.map((opt) => (
                      <option key={opt || 'empty'} value={opt}>
                        {opt || '— default —'}
                      </option>
                    ))}
                  </select>
                ) : (
                  <input
                    type="text"
                    aria-label={f.label}
                    value={fields[f.key] ?? ''}
                    placeholder={f.placeholder}
                    onChange={(e) => editFields((prev) => ({ ...prev, [f.key]: e.target.value }))}
                    className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 font-mono"
                  />
                )}
              </label>
            ))}
          </div>

          <div className="flex flex-wrap items-center gap-2 pt-2">
            <button
              type="button"
              disabled={renderMutation.isPending}
              onClick={() => renderMutation.mutate()}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
            >
              <Eye className="h-3.5 w-3.5" aria-hidden="true" />
              Preview Diff
            </button>
            <button
              type="button"
              disabled={stageDraftMutation.isPending}
              onClick={() => stageDraftMutation.mutate()}
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-50"
            >
              <Plus className="h-3.5 w-3.5" aria-hidden="true" />
              Stage into Draft
            </button>
          </div>

          {rendered && (
            <div className="space-y-2 rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-950 p-3 text-[11px] font-mono text-slate-200">
              <div className="flex items-center justify-between text-slate-400">
                <span className="inline-flex items-center gap-1.5">
                  <FileDiff className="h-3.5 w-3.5" aria-hidden="true" />
                  {rendered.path} ({rendered.matched ? 'update existing block' : 'append new block'})
                </span>
              </div>
              <pre className="overflow-x-auto whitespace-pre-wrap">{rendered.diff || '(no changes)'}</pre>
            </div>
          )}
        </div>

        <div className="space-y-4">
          <div className="space-y-3 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4">
            <h3 className="inline-flex items-center gap-1.5 text-sm font-semibold">
              <Search className="h-4 w-4 text-sky-500" aria-hidden="true" />
              Inspect Inheritance Provenance
            </h3>
            <p className="text-xs text-slate-500">
              Load an existing object to inspect which template supplies each directive.
            </p>
            {objectType === 'service' && (
              <input
                type="text"
                value={provHost}
                onChange={(e) => setProvHost(e.target.value)}
                placeholder="Host name (e.g. web-01)"
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2.5 py-1.5 text-xs font-mono"
              />
            )}
            <div className="flex gap-2">
              <input
                type="text"
                value={provName}
                onChange={(e) => setProvName(e.target.value)}
                placeholder={objectType === 'service' ? 'Service description' : 'Host name (e.g. web-01)'}
                className="flex-1 rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2.5 py-1.5 text-xs font-mono"
              />
              <button
                type="button"
                disabled={provMutation.isPending || !provName.trim()}
                onClick={() => provMutation.mutate()}
                className="rounded-lg bg-slate-800 px-3 py-1.5 text-xs font-medium text-white hover:bg-slate-700 disabled:opacity-40"
              >
                Load
              </button>
            </div>

            {provenance && (
              <div className="space-y-1.5 max-h-64 overflow-y-auto text-[11px] font-mono">
                <div className="text-slate-500">
                  {provenance.file}:{provenance.line}
                  {provenance.templates.length > 0 ? ` · templates: ${provenance.templates.join(' → ')}` : ''}
                </div>
                {provenance.fields.map((f) => (
                  <div
                    key={f.key}
                    className="flex items-center justify-between gap-2 rounded bg-slate-50 dark:bg-slate-950/60 px-2 py-1"
                  >
                    <div className="min-w-0 truncate">
                      <span className="font-semibold">{f.key}</span> = <span>{f.value}</span>
                    </div>
                    <span
                      className={`shrink-0 rounded px-1.5 py-0.5 text-[10px] ${
                        f.source_type === 'template'
                          ? 'bg-violet-500/15 text-violet-600 dark:text-violet-400'
                          : 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-400'
                      }`}
                    >
                      {f.source_type === 'template' ? `from ${f.source_name}` : 'local'}
                    </span>
                  </div>
                ))}
              </div>
            )}
          </div>

          <div className="space-y-3 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4">
            <h3 className="inline-flex items-center gap-1.5 text-sm font-semibold">
              <Sparkles className="h-4 w-4 text-amber-500" aria-hidden="true" />
              Bulk Attribute Edit
            </h3>
            <p className="text-xs text-slate-500">
              Update one directive across many hosts at once inside a single validated draft.
            </p>
            <textarea
              rows={2}
              value={bulkTargets}
              onChange={(e) => setBulkTargets(e.target.value)}
              placeholder="web-01, web-02, app-01"
              aria-label="Bulk host targets"
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent p-2 text-xs font-mono"
            />
            <div className="grid grid-cols-2 gap-2">
              <input
                type="text"
                value={bulkKey}
                onChange={(e) => setBulkKey(e.target.value)}
                aria-label="Bulk directive key"
                placeholder="fushinban_sla_target"
                className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2.5 py-1.5 text-xs font-mono"
              />
              <input
                type="text"
                value={bulkVal}
                onChange={(e) => setBulkVal(e.target.value)}
                aria-label="Bulk directive value"
                placeholder="99.9"
                className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2.5 py-1.5 text-xs font-mono"
              />
            </div>
            <button
              type="button"
              disabled={bulkMutation.isPending || !bulkTargets.trim() || !bulkKey.trim()}
              onClick={() => bulkMutation.mutate()}
              className="w-full rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-1.5 text-xs font-semibold text-sky-700 dark:text-sky-300 hover:bg-sky-500/20 disabled:opacity-40"
            >
              Stage Bulk Edit Draft
            </button>
          </div>
        </div>
      </div>
    </div>
  );
};
