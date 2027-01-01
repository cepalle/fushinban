// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { CheckCircle2, FileCheck2, Send, Trash2 } from 'lucide-react';
import { getErrorMessage } from '../../api/client';
import {
  enterpriseApi,
  type ConfigDraft,
  type DraftValidationResponse,
} from '../../api/enterprise';
import { invalidateAfterConfigChange, queryKeys } from '../../api/queryKeys';
import type { AuthUser } from '../../api/types';
import { assertNever } from '../../utils/assertNever';
import { QueryStateGuard } from '../QueryStateGuard';
import { ToastBanner, type ToastNotice } from '../ToastBanner';
import { ValidationResultPanel } from './ValidationResultPanel';
import { t } from '../../i18n/i18n';

interface DraftStatusPresentation {
  readonly badgeClass: string;
  readonly label: string;
  readonly actionable: boolean;
  readonly applyLabel: string;
  readonly canSubmitForReview: boolean;
}

function draftStatusPresentation(status: ConfigDraft['status']): DraftStatusPresentation {
  switch (status) {
    case 'applied':
      return {
        badgeClass: 'bg-emerald-500/15 text-emerald-800 dark:text-emerald-400 border-emerald-500/30',
        label: t('applied'),
        actionable: false,
        applyLabel: t('Apply & Reload'),
        canSubmitForReview: false,
      };
    case 'pending_review':
      return {
        badgeClass: 'bg-amber-500/15 text-amber-800 dark:text-amber-400 border-amber-500/30',
        label: t('pending review'),
        actionable: true,
        applyLabel: t('Approve & Apply'),
        canSubmitForReview: false,
      };
    case 'discarded':
      return {
        badgeClass: 'bg-slate-500/15 text-slate-600 dark:text-slate-400 border-slate-500/30',
        label: t('discarded'),
        actionable: false,
        applyLabel: t('Apply & Reload'),
        canSubmitForReview: false,
      };
    case 'draft':
      return {
        badgeClass: 'bg-sky-500/15 text-sky-700 dark:text-sky-400 border-sky-500/30',
        label: t('draft'),
        actionable: true,
        applyLabel: t('Apply & Reload'),
        canSubmitForReview: true,
      };
    default:
      return assertNever(status, 'DraftWorkbench ConfigDraft status');
  }
}

function canApplyDraftForStatus(status: ConfigDraft['status'], isAdmin: boolean): boolean {
  switch (status) {
    case 'draft':
      return true;
    case 'pending_review':
      return isAdmin;
    case 'applied':
    case 'discarded':
      return false;
    default:
      return assertNever(status, 'DraftWorkbench canApplyDraftForStatus');
  }
}

export const DraftWorkbench: React.FC<{ user: AuthUser }> = ({ user }) => {
  const qc = useQueryClient();
  const isAdmin = user.role === 'admin';
  const canEditConfig = isAdmin || user.can_manage_config === true;
  const [validations, setValidations] = useState<Record<string, DraftValidationResponse>>({});
  const [notice, setNotice] = useState<ToastNotice | null>(null);

  const draftsQuery = useQuery({
    queryKey: queryKeys.configDrafts,
    queryFn: () => enterpriseApi.listConfigDrafts(),
    enabled: canEditConfig,
  });

  const validateMutation = useMutation({
    mutationFn: (id: string) => enterpriseApi.validateConfigDraft(id),
    onSuccess: (res) => {
      setValidations((prev) => ({ ...prev, [res.draft_id]: res }));
      setNotice({
        kind: res.valid ? 'success' : 'error',
        message: res.valid
          ? t('Draft validated cleanly against the live configuration.')
          : t('Validation failed with {count} error(s).', { count: res.errors.length }),
      });
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: getErrorMessage(err, t('Validation failed')) });
    },
  });

  const submitMutation = useMutation({
    mutationFn: (id: string) => enterpriseApi.submitConfigDraft(id),
    onSuccess: (d) => {
      setNotice({ kind: 'success', message: t('Draft "{title}" submitted for admin review.', { title: d.title }) });
      void qc.invalidateQueries({ queryKey: queryKeys.configDrafts });
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: getErrorMessage(err, t('Submit failed')) });
    },
  });

  const applyMutation = useMutation({
    mutationFn: (id: string) => enterpriseApi.applyConfigDraft(id),
    onSuccess: (res) => {
      setNotice({
        kind: 'success',
        message: t('Applied "{title}" ({paths}) and reloaded Arbiter.', { title: res.draft.title, paths: res.applied_paths.join(', ') }),
      });
      void invalidateAfterConfigChange(qc, { includePacks: true, includeRuntime: true });
    },
    onError: (err) => {
      setNotice({ kind: 'error', message: getErrorMessage(err, t('Apply failed')) });
    },
  });

  const deleteMutation = useMutation({
    mutationFn: (id: string) => enterpriseApi.deleteConfigDraft(id),
    onSuccess: () => {
      setNotice({ kind: 'success', message: t('Draft removed.') });
      void qc.invalidateQueries({ queryKey: queryKeys.configDrafts });
    },
    onError: (err) => {
      setNotice({
        kind: 'error',
        message: getErrorMessage(err, t('Failed to delete draft')),
      });
    },
  });

  const drafts = draftsQuery.data ?? [];

  if (!canEditConfig) {
    return (
      <div className="rounded-2xl border border-amber-500/30 bg-amber-500/10 p-6 text-xs text-amber-800 dark:text-amber-300">
        {t('Administrator or delegated config editor access is required to manage configuration drafts.')}
      </div>
    );
  }

  return (
    <div className="space-y-4">
      {notice && <ToastBanner notice={notice} onDismiss={() => setNotice(null)} />}

      <QueryStateGuard
        isLoading={draftsQuery.isLoading}
        isError={draftsQuery.isError}
        error={draftsQuery.error}
        hasData={Boolean(draftsQuery.data)}
        loadingLabel={t('Loading configuration drafts…')}
        title={t('Unable to load configuration drafts')}
        onRetry={() => void draftsQuery.refetch()}
      >
        {drafts.length === 0 ? (
          <div className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-10 text-center text-sm text-slate-600 dark:text-slate-400">
            {t('No staged change drafts yet. Use the Object Forms tab, Business Indicators builder, or Scheduled Collectors to stage changes.')}
          </div>
        ) : (
          <div className="space-y-4">
            {drafts.map((d) => {
              const val = validations[d.id];
              const presentation = draftStatusPresentation(d.status);
              const canApplyDraft = canApplyDraftForStatus(d.status, isAdmin);
              const canDeleteDraft = isAdmin || d.author === user.username;
              return (
                <div
                  key={d.id}
                  className="rounded-2xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900/70 p-5 space-y-3"
                >
                  <div className="flex flex-wrap items-start justify-between gap-3">
                    <div>
                      <div className="flex items-center gap-2">
                        <span
                          className={`rounded border px-2 py-0.5 font-mono text-[10px] uppercase ${presentation.badgeClass}`}
                        >
                          {presentation.label}
                        </span>
                        <h3 className="text-base font-semibold">{d.title}</h3>
                      </div>
                      <p className="mt-1 text-xs text-slate-600 dark:text-slate-400 font-mono">
                        {[
                          d.id,
                          t('author: {name}', { name: d.author }),
                          t('{count} file(s)', { count: d.changes.length }),
                          d.reviewer && t('reviewed by {name}', { name: d.reviewer }),
                        ]
                          .filter(Boolean)
                          .join(' · ')}
                      </p>
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                      {presentation.actionable && (
                        <>
                          <button
                            type="button"
                            disabled={validateMutation.isPending}
                            onClick={() => validateMutation.mutate(d.id)}
                            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium hover:bg-slate-100 dark:hover:bg-slate-800"
                          >
                            <FileCheck2 className="h-3.5 w-3.5" aria-hidden="true" />
                            {t('Validate')}
                          </button>
                          {presentation.canSubmitForReview && !isAdmin && (
                            <button
                              type="button"
                              disabled={submitMutation.isPending}
                              onClick={() => submitMutation.mutate(d.id)}
                              className="inline-flex items-center gap-1.5 rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-1.5 text-xs font-semibold text-amber-800 dark:text-amber-300"
                            >
                              <Send className="h-3.5 w-3.5" aria-hidden="true" />
                              {t('Submit for Review')}
                            </button>
                          )}
                          {canApplyDraft ? (
                            <button
                              type="button"
                              disabled={applyMutation.isPending}
                              onClick={() => applyMutation.mutate(d.id)}
                              className="inline-flex items-center gap-1.5 rounded-lg bg-emerald-700 px-3 py-1.5 text-xs font-semibold text-white hover:bg-emerald-800 disabled:opacity-50"
                            >
                              <CheckCircle2 className="h-3.5 w-3.5" aria-hidden="true" />
                              {presentation.applyLabel}
                            </button>
                          ) : (
                            <span className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-2.5 py-1 text-[11px] font-medium text-amber-800 dark:text-amber-300">
                              {t('Awaiting admin approval')}
                            </span>
                          )}
                        </>
                      )}
                      {canDeleteDraft && (
                        <button
                          type="button"
                          disabled={deleteMutation.isPending}
                          onClick={() => deleteMutation.mutate(d.id)}
                          aria-label={t('Delete draft {title}', { title: d.title })}
                          className="rounded-lg p-1.5 text-slate-600 dark:text-slate-400 hover:bg-rose-500/10 hover:text-rose-500 disabled:opacity-50"
                        >
                          <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                        </button>
                      )}
                    </div>
                  </div>

                  <div className="space-y-2">
                    {d.changes.map((ch) => (
                      <div key={`${d.id}:${ch.path}`} className="rounded-xl border border-slate-200 dark:border-slate-800 p-3 text-xs">
                        <div className="font-mono font-semibold text-sky-700 dark:text-sky-400">
                          [{ch.action.toUpperCase()}] {ch.path}
                          {ch.summary ? <span className="ml-2 font-sans font-normal text-slate-600 dark:text-slate-400">— {ch.summary}</span> : null}
                        </div>
                      </div>
                    ))}
                  </div>

                  {val && (
                    <div className="space-y-2">
                      <ValidationResultPanel
                        result={val}
                        validLabel={t('Validation passed')}
                        invalidLabel={t('Validation failed')}
                        compact
                      />
                      {val.diffs.map((df) =>
                        df.diff ? (
                          <pre
                            key={df.path}
                            tabIndex={0}
                            className="overflow-x-auto rounded-lg bg-slate-950 p-3 font-mono text-[11px] text-slate-200"
                          >
                            {df.diff}
                          </pre>
                        ) : null,
                      )}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </QueryStateGuard>
    </div>
  );
};
