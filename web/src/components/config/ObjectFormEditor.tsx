// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useReducer, useRef } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Eye, FileDiff, Layers, Plus, Search, Sparkles } from 'lucide-react';
import { getErrorMessage } from '../../api/client';
import { enterpriseApi } from '../../api/enterprise';
import { queryKeys } from '../../api/queryKeys';
import type { AuthUser } from '../../api/types';
import { QueryStateGuard } from '../QueryStateGuard';
import { ToastBanner } from '../ToastBanner';
import {
  OBJECT_TYPES,
  createInitialObjectFormModel,
  getFreshPreview,
  isRenderingPreview,
  isStagingDraft,
  parseBulkTargetNames,
  updateObjectForm,
} from './objectFormMachine';
import { t } from '../../i18n/i18n';

export const ObjectFormEditor: React.FC<{
  user?: AuthUser;
  onDraftCreated?: (draftId: string) => void;
}> = ({ user, onDraftCreated }) => {
  const qc = useQueryClient();
  const isAdmin = user === undefined ? true : user.role === 'admin';
  const canEditConfig =
    user === undefined ? true : user.role === 'admin' || user.can_manage_config === true;

  const [model, dispatch] = useReducer(
    updateObjectForm,
    undefined,
    createInitialObjectFormModel,
  );
  const onDraftCreatedRef = useRef(onDraftCreated);
  useEffect(() => {
    onDraftCreatedRef.current = onDraftCreated;
  }, [onDraftCreated]);

  const schemaQuery = useQuery({
    queryKey: queryKeys.configObjectSchema,
    queryFn: () => enterpriseApi.configObjectSchema(),
    enabled: canEditConfig,
  });

  // Execute render preview effect driven purely by model.preview === 'rendering'.
  useEffect(() => {
    if (model.preview.tag !== 'rendering') return;
    const { version, request } = model.preview;
    let cancelled = false;
    void enterpriseApi
      .renderConfigBlock({
        ...request,
        directives: { ...request.directives },
      })
      .then((data) => {
        if (cancelled) return;
        dispatch({ type: 'render_succeeded', version, data });
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        dispatch({
          type: 'render_failed',
          version,
          message: getErrorMessage(err, t('Render preview failed')),
        });
      });
    return () => {
      cancelled = true;
    };
  }, [model.preview]);

  // Execute draft staging effect driven purely by model.staging === 'creating_draft'.
  useEffect(() => {
    if (model.staging.tag !== 'creating_draft') return;
    const { version, payload } = model.staging;
    let cancelled = false;
    void enterpriseApi
      .createConfigDraft({
        title: payload.title,
        changes: [...payload.changes],
      })
      .then((draft) => {
        void qc.invalidateQueries({ queryKey: queryKeys.configDrafts });
        if (cancelled) return;
        dispatch({
          type: 'stage_draft_succeeded',
          version,
          draftId: draft.id,
          title: draft.title,
        });
        onDraftCreatedRef.current?.(draft.id);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        dispatch({
          type: 'stage_draft_failed',
          version,
          message: getErrorMessage(err, t('Failed to stage draft')),
        });
      });
    return () => {
      cancelled = true;
    };
  }, [model.staging, qc]);

  const provMutation = useMutation({
    mutationFn: () =>
      enterpriseApi.configProvenance({
        type: model.objectType === 'service' ? 'service' : 'host',
        name: model.objectType === 'service' ? undefined : model.provName.trim(),
        host: model.objectType === 'service' ? model.provHost.trim() : undefined,
        service: model.objectType === 'service' ? model.provName.trim() : undefined,
      }),
    onSuccess: (provenance) => {
      dispatch({ type: 'provenance_loaded', provenance });
    },
    onError: (err) => {
      dispatch({
        type: 'provenance_failed',
        message: getErrorMessage(err, t('Object not found')),
      });
    },
  });

  const bulkMutation = useMutation({
    mutationFn: () => {
      const targets = parseBulkTargetNames(model.bulkTargets).map((name) => ({ name }));
      return enterpriseApi.createBulkConfigDraft({
        title: `Bulk set ${model.bulkKey.trim()}=${model.bulkVal.trim()} on ${targets.length} host(s)`,
        object_type: 'host',
        targets,
        set_directives: { [model.bulkKey.trim()]: model.bulkVal.trim() },
      });
    },
    onSuccess: (draft) => {
      dispatch({ type: 'bulk_draft_succeeded', title: draft.title });
      void qc.invalidateQueries({ queryKey: queryKeys.configDrafts });
      onDraftCreatedRef.current?.(draft.id);
    },
    onError: (err) => {
      dispatch({
        type: 'bulk_draft_failed',
        message: getErrorMessage(err, t('Bulk draft failed')),
      });
    },
  });

  const activeSchema = schemaQuery.data?.schemas[model.objectType] ?? [];
  const templateSuggestions =
    model.objectType === 'service'
      ? (schemaQuery.data?.templates.service ?? [])
      : model.objectType === 'contact'
        ? (schemaQuery.data?.templates.contact ?? [])
        : (schemaQuery.data?.templates.host ?? []);

  const rendered = getFreshPreview(model);
  const rendering = isRenderingPreview(model);
  const staging = isStagingDraft(model);

  if (!canEditConfig) {
    return (
      <div className="rounded-2xl border border-amber-500/30 bg-amber-500/10 p-6 text-xs text-amber-800 dark:text-amber-300">
        {t('Administrator or delegated config editor access is required to use Structured Object Forms and Bulk Attribute Edit.')}
      </div>
    );
  }

  return (
    <div className="space-y-5">
      {model.notice && (
        <ToastBanner notice={model.notice} onDismiss={() => dispatch({ type: 'dismiss_notice' })} />
      )}
      {!isAdmin && (
        <div className="rounded-xl border border-sky-500/30 bg-sky-500/10 px-4 py-2.5 text-xs text-sky-700 dark:text-sky-300">
          {t('Delegated editor mode — staged drafts are scoped to your assigned contact objects and can be submitted for admin review.')}
        </div>
      )}

      <div className="grid grid-cols-1 gap-5 lg:grid-cols-3">
        <div className="space-y-4 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 lg:col-span-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h2 className="text-base font-semibold">{t('Structured Object Form')}</h2>
              <p className="text-xs text-slate-600 dark:text-slate-400">
                {t('Generates surgical .cfg edits while preserving surrounding comments and formatting.')}
              </p>
            </div>
            <div className="flex flex-wrap gap-1">
              {OBJECT_TYPES.map((ot) => (
                <button
                  key={ot.id}
                  type="button"
                  onClick={() => dispatch({ type: 'select_object_type', objectType: ot.id })}
                  className={`rounded-lg px-2.5 py-1 text-xs font-medium ${
                    model.objectType === ot.id
                      ? 'bg-sky-700 text-white'
                      : 'border border-slate-300 dark:border-slate-700 text-slate-600 dark:text-slate-300'
                  }`}
                >
                  {t(ot.label)}
                </button>
              ))}
            </div>
          </div>

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="space-y-1 text-xs">
              <span className="font-medium text-slate-600 dark:text-slate-300">{t('Target .cfg file')}</span>
              <input
                type="text"
                value={model.targetPath}
                onChange={(e) => dispatch({ type: 'set_target_path', path: e.target.value })}
                aria-label={t('Target config file')}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 font-mono"
              />
            </label>
            <label className="space-y-1 text-xs">
              <span className="font-medium text-slate-600 dark:text-slate-300">{t('Draft title (optional)')}</span>
              <input
                type="text"
                value={model.draftTitle}
                onChange={(e) => dispatch({ type: 'set_draft_title', title: e.target.value })}
                placeholder={t('e.g. Provision web-03 with SLA')}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5"
              />
            </label>
          </div>

          <QueryStateGuard
            isLoading={schemaQuery.isLoading}
            isError={schemaQuery.isError}
            error={schemaQuery.error}
            hasData={Boolean(schemaQuery.data)}
            loadingLabel={t('Loading object form schema…')}
            title={t('Unable to load object form schema')}
            onRetry={() => void schemaQuery.refetch()}
          >
            {templateSuggestions.length > 0 && (
              <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                <span className="text-slate-600 dark:text-slate-400 inline-flex items-center gap-1">
                  <Layers className="h-3 w-3" aria-hidden="true" />{' '}{t('Available templates:')}
                </span>
                {templateSuggestions.slice(0, 12).map((tpl) => (
                  <button
                    key={tpl}
                    type="button"
                    onClick={() => dispatch({ type: 'append_template', template: tpl })}
                    className="rounded-full border border-sky-500/35 bg-sky-500/10 px-2 py-0.5 font-mono text-sky-700 dark:text-sky-300 hover:bg-sky-500/20"
                  >
                    + {tpl}
                  </button>
                ))}
              </div>
            )}

            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              {activeSchema.map((f) => (
                <label key={f.key} className="space-y-1 text-xs">
                  <span className="font-medium text-slate-600 dark:text-slate-300">
                    {f.label}
                    {f.required ? <span className="text-rose-800 dark:text-rose-400"> *</span> : null}
                  </span>
                  {f.kind === 'select' && f.options ? (
                    <select
                      aria-label={f.label}
                      value={model.fields[f.key] ?? ''}
                      onChange={(e) =>
                        dispatch({ type: 'set_field', key: f.key, value: e.target.value })
                      }
                      className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-1.5"
                    >
                      {f.options.map((opt) => (
                        <option key={opt || 'empty'} value={opt}>
                          {opt || t('— default —')}
                        </option>
                      ))}
                    </select>
                  ) : (
                    <input
                      type="text"
                      aria-label={f.label}
                      value={model.fields[f.key] ?? ''}
                      placeholder={f.placeholder}
                      onChange={(e) =>
                        dispatch({ type: 'set_field', key: f.key, value: e.target.value })
                      }
                      className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-3 py-1.5 font-mono"
                    />
                  )}
                </label>
              ))}
            </div>
          </QueryStateGuard>

          <div className="flex flex-wrap items-center gap-2 pt-2">
            <button
              type="button"
              disabled={rendering}
              onClick={() => dispatch({ type: 'request_preview' })}
              className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
            >
              <Eye className="h-3.5 w-3.5" aria-hidden="true" />
              {t('Preview Diff')}
            </button>
            <button
              type="button"
              disabled={staging}
              onClick={() => dispatch({ type: 'request_stage_draft' })}
              className="inline-flex items-center gap-1.5 rounded-lg bg-sky-700 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
            >
              <Plus className="h-3.5 w-3.5" aria-hidden="true" />
              {t('Stage into Draft')}
            </button>
          </div>

          {rendered && (
            <div className="space-y-2 rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-950 p-3 text-[11px] font-mono text-slate-200">
              <div className="flex items-center justify-between text-slate-400">
                <span className="inline-flex items-center gap-1.5">
                  <FileDiff className="h-3.5 w-3.5" aria-hidden="true" />
                  {rendered.path} ({rendered.matched ? t('update existing block') : t('append new block')})
                </span>
              </div>
              <pre tabIndex={0} className="overflow-x-auto whitespace-pre-wrap">{rendered.diff || t('(no changes)')}</pre>
            </div>
          )}
        </div>

        <div className="space-y-4">
          <div className="space-y-3 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4">
            <h3 className="inline-flex items-center gap-1.5 text-sm font-semibold">
              <Search className="h-4 w-4 text-sky-500" aria-hidden="true" />
              {t('Inspect Inheritance Provenance')}
            </h3>
            <p className="text-xs text-slate-600 dark:text-slate-400">
              {t('Load an existing object to inspect which template supplies each directive.')}
            </p>
            {model.objectType === 'service' && (
              <input
                type="text"
                value={model.provHost}
                onChange={(e) => dispatch({ type: 'set_prov_host', value: e.target.value })}
                placeholder={t('Host name (e.g. web-01)')}
                className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2.5 py-1.5 text-xs font-mono"
              />
            )}
            <div className="flex gap-2">
              <input
                type="text"
                value={model.provName}
                onChange={(e) => dispatch({ type: 'set_prov_name', value: e.target.value })}
                placeholder={model.objectType === 'service' ? t('Service description') : t('Host name (e.g. web-01)')}
                className="flex-1 rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2.5 py-1.5 text-xs font-mono"
              />
              <button
                type="button"
                disabled={provMutation.isPending || !model.provName.trim()}
                onClick={() => provMutation.mutate()}
                className="rounded-lg bg-slate-800 px-3 py-1.5 text-xs font-medium text-white hover:bg-slate-700 disabled:opacity-40"
              >
                {t('Load')}
              </button>
            </div>

            {model.provenance && (
              <div tabIndex={0} className="space-y-1.5 max-h-64 overflow-y-auto text-[11px] font-mono">
                <div className="text-slate-600 dark:text-slate-400">
                  {model.provenance.file}:{model.provenance.line}
                  {model.provenance.templates.length > 0
                    ? ` · ${t('templates: {names}', { names: model.provenance.templates.join(' → ') })}`
                    : ''}
                </div>
                {model.provenance.fields.map((f) => (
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
                          ? 'bg-violet-500/15 text-violet-700 dark:text-violet-400'
                          : 'bg-emerald-500/15 text-emerald-800 dark:text-emerald-400'
                      }`}
                    >
                      {f.source_type === 'template' ? t('from {sourceName}', { sourceName: f.source_name }) : t('local')}
                    </span>
                  </div>
                ))}
              </div>
            )}
          </div>

          <div className="space-y-3 rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-4">
            <h3 className="inline-flex items-center gap-1.5 text-sm font-semibold">
              <Sparkles className="h-4 w-4 text-amber-500" aria-hidden="true" />
              {t('Bulk Attribute Edit')}
            </h3>
            <p className="text-xs text-slate-600 dark:text-slate-400">
              {t('Update one directive across many hosts at once inside a single validated draft.')}
            </p>
            <textarea
              rows={2}
              value={model.bulkTargets}
              onChange={(e) => dispatch({ type: 'set_bulk_targets', value: e.target.value })}
              placeholder="web-01, web-02, app-01"
              aria-label={t('Bulk host targets')}
              className="w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent p-2 text-xs font-mono"
            />
            <div className="grid grid-cols-2 gap-2">
              <input
                type="text"
                value={model.bulkKey}
                onChange={(e) => dispatch({ type: 'set_bulk_key', value: e.target.value })}
                aria-label={t('Bulk directive key')}
                placeholder="fushinban_sla_target"
                className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2.5 py-1.5 text-xs font-mono"
              />
              <input
                type="text"
                value={model.bulkVal}
                onChange={(e) => dispatch({ type: 'set_bulk_val', value: e.target.value })}
                aria-label={t('Bulk directive value')}
                placeholder="99.9"
                className="rounded-lg border border-slate-300 dark:border-slate-700 bg-transparent px-2.5 py-1.5 text-xs font-mono"
              />
            </div>
            <button
              type="button"
              disabled={bulkMutation.isPending || !model.bulkTargets.trim() || !model.bulkKey.trim()}
              onClick={() => bulkMutation.mutate()}
              className="w-full rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-1.5 text-xs font-semibold text-sky-700 dark:text-sky-300 hover:bg-sky-500/20 disabled:opacity-40"
            >
              {t('Stage Bulk Edit Draft')}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
};
