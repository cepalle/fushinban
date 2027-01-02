// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useState } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { api, getErrorMessage } from '../../api/client';
import { queryKeys } from '../../api/queryKeys';
import type {
  GroupDowntimeResponse,
  ObjectType,
  RecurringDowntimeTargetType,
} from '../../api/types';
import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { FilterCombobox } from '../FilterCombobox';
import { ModalDialog } from '../ModalDialog';
import { SegmentedControl } from '../SegmentedControl';
import { DowntimeWindowFields } from '../commands/DowntimeWindowFields';
import type { DowntimePresetId } from '../commands/commandModalMachine';
import {
  resolveDowntimePreset,
  toLocalDateTimeInput,
} from '../../utils/commandBuilder';
import {
  isGroupDowntimeTargetType,
  supportsIncludeServices,
  supportsPropagate,
} from '../../utils/recurringSchedulePure';
import { show, t } from '../../i18n/i18n';

export type AnnotationModalKind = 'downtime' | 'comment' | null;

export type AnnotationSuccessResult =
  | { readonly kind: 'downtime'; readonly groupResult?: GroupDowntimeResponse }
  | { readonly kind: 'comment' };

interface CreateAnnotationModalProps {
  readonly kind: AnnotationModalKind;
  readonly initialHost?: string;
  readonly onClose: () => void;
  readonly onSuccess: (result: AnnotationSuccessResult) => void;
}

/**
 * Direct modal launcher on DowntimesPage for scheduling a maintenance downtime (against a host,
 * service, hostgroup, servicegroup, or realm) or adding an operator comment (host or service).
 */
export const CreateAnnotationModal: React.FC<CreateAnnotationModalProps> = ({
  kind,
  initialHost = '',
  onClose,
  onSuccess,
}) => {
  const open = kind !== null;
  const [targetType, setTargetType] = useState<RecurringDowntimeTargetType>('host');
  const [hostName, setHostName] = useState(initialHost);
  const [hostSearch, setHostSearch] = useState(initialHost);
  const [serviceDesc, setServiceDesc] = useState('');
  const [serviceSearch, setServiceSearch] = useState('');
  const [groupTarget, setGroupTarget] = useState('');
  const [groupTargetSearch, setGroupTargetSearch] = useState('');
  const [includeServices, setIncludeServices] = useState(false);
  const [propagate, setPropagate] = useState(false);
  const [comment, setComment] = useState('');
  const [persistent, setPersistent] = useState(false);
  const [durationPreset, setDurationPreset] = useState<DowntimePresetId>('2');
  const [customStart, setCustomStart] = useState('');
  const [customEnd, setCustomEnd] = useState('');
  const [validationError, setValidationError] = useState('');

  useEffect(() => {
    if (!open) return;
    const nowMs = Date.now();
    setTargetType('host');
    setHostName(initialHost);
    setHostSearch(initialHost);
    setServiceDesc('');
    setServiceSearch('');
    setGroupTarget('');
    setGroupTargetSearch('');
    setIncludeServices(false);
    setPropagate(false);
    setComment('');
    setPersistent(false);
    setDurationPreset('2');
    setCustomStart(toLocalDateTimeInput(nowMs));
    setCustomEnd(toLocalDateTimeInput(nowMs + 2 * 3600 * 1000));
    setValidationError('');
  }, [open, initialHost, kind]);

  const effectiveTargetType: RecurringDowntimeTargetType =
    kind === 'comment' && targetType !== 'host' && targetType !== 'service' ? 'host' : targetType;
  const isGroupMode = kind === 'downtime' && isGroupDowntimeTargetType(effectiveTargetType);

  const trimmedHostSearch = hostSearch.trim();
  const debouncedHost = useDebouncedValue(trimmedHostSearch, 200);
  const hostsQuery = useQuery({
    queryKey: [...queryKeys.hosts, 'annotation-modal-picker', debouncedHost],
    queryFn: () => api.hostsPage({ q: debouncedHost || undefined, limit: 100 }),
    enabled: open && !isGroupMode,
    staleTime: 60_000,
  });

  const effectiveHost = hostSearch.trim();
  const trimmedServiceSearch = serviceSearch.trim();
  const debouncedService = useDebouncedValue(trimmedServiceSearch, 200);
  const servicesQuery = useQuery({
    queryKey: [...queryKeys.services, 'annotation-modal-picker', effectiveHost, debouncedService],
    queryFn: () =>
      api.servicesPage({
        host: effectiveHost,
        q: debouncedService || undefined,
        limit: 100,
      }),
    enabled: open && effectiveTargetType === 'service' && effectiveHost.length > 0,
    staleTime: 60_000,
  });

  const filterValuesQuery = useQuery({
    queryKey: queryKeys.filterValues,
    queryFn: api.getFilterValues,
    enabled: open && isGroupMode,
    staleTime: 5 * 60_000,
  });

  const hostOptions = (hostsQuery.data?.items ?? []).map((h) => h.name);
  const serviceOptions = (servicesQuery.data?.items ?? []).map((s) => s.description);
  const hostsLoading = hostsQuery.isFetching || trimmedHostSearch !== debouncedHost;
  const servicesLoading = servicesQuery.isFetching || trimmedServiceSearch !== debouncedService;

  const groupOptions =
    effectiveTargetType === 'hostgroup'
      ? (filterValuesQuery.data?.host_groups ?? [])
      : effectiveTargetType === 'servicegroup'
        ? (filterValuesQuery.data?.service_groups ?? [])
        : effectiveTargetType === 'realm'
          ? (filterValuesQuery.data?.realms ?? [])
          : [];
  const effectiveGroupTarget = groupTargetSearch.trim();

  const mutation = useMutation({
    mutationFn: async (): Promise<AnnotationSuccessResult | undefined> => {
      if (kind === null) return undefined;
      if (kind === 'downtime') {
        const res = resolveDowntimePreset(durationPreset, customStart, customEnd, Date.now());
        if (!res.ok) {
          throw new Error(show(res.error));
        }
        if (isGroupDowntimeTargetType(effectiveTargetType)) {
          const groupResult = await api.scheduleGroupDowntime({
            target_type: effectiveTargetType,
            target_name: effectiveGroupTarget,
            include_services: supportsIncludeServices(effectiveTargetType)
              ? includeServices
              : false,
            propagate: supportsPropagate(effectiveTargetType) ? propagate : false,
            comment: comment.trim() || 'Scheduled maintenance',
            start_time: res.value.startTime,
            end_time: res.value.endTime,
          });
          return { kind: 'downtime', groupResult };
        }

        const objType: ObjectType = effectiveTargetType === 'service' ? 'service' : 'host';
        const service = objType === 'service' ? serviceSearch.trim() : undefined;
        await api.scheduleDowntime({
          object_type: objType,
          host_name: effectiveHost,
          service_desc: service,
          comment: comment.trim() || 'Scheduled maintenance',
          start_time: res.value.startTime,
          end_time: res.value.endTime,
        });
        return { kind: 'downtime' };
      }

      const objType: ObjectType = effectiveTargetType === 'service' ? 'service' : 'host';
      const service = objType === 'service' ? serviceSearch.trim() : undefined;
      await api.addComment({
        object_type: objType,
        host_name: effectiveHost,
        service_desc: service,
        content: comment.trim(),
        persistent,
      });
      return { kind: 'comment' };
    },
    onSuccess: (result) => {
      if (result) onSuccess(result);
      onClose();
    },
  });

  if (!kind) return null;
  const busy = mutation.isPending;

  const handleSubmit = (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    setValidationError('');
    if (isGroupMode) {
      if (!effectiveGroupTarget) {
        if (effectiveTargetType === 'hostgroup') {
          setValidationError(t('Hostgroup name is required.'));
        } else if (effectiveTargetType === 'servicegroup') {
          setValidationError(t('Servicegroup name is required.'));
        } else {
          setValidationError(t('Realm name is required.'));
        }
        return;
      }
    } else {
      if (!effectiveHost) {
        setValidationError(t('Host name is required.'));
        return;
      }
      if (effectiveTargetType === 'service' && !serviceSearch.trim()) {
        setValidationError(t('Service description is required.'));
        return;
      }
    }

    if (kind === 'downtime') {
      const res = resolveDowntimePreset(durationPreset, customStart, customEnd, Date.now());
      if (!res.ok) {
        setValidationError(show(res.error));
        return;
      }
    } else if (!comment.trim()) {
      setValidationError(t('Comment text is required.'));
      return;
    }
    mutation.mutate();
  };

  const errMsg =
    validationError ||
    (mutation.error ? getErrorMessage(mutation.error, t('Command failed')) : '');

  const groupFieldLabel =
    effectiveTargetType === 'hostgroup'
      ? t('Hostgroup')
      : effectiveTargetType === 'servicegroup'
        ? t('Servicegroup')
        : t('Realm');
  const groupFieldPlaceholder =
    effectiveTargetType === 'hostgroup'
      ? t('Select or enter hostgroup…')
      : effectiveTargetType === 'servicegroup'
        ? t('Select or enter servicegroup…')
        : t('Select or enter realm…');

  return (
    <ModalDialog
      open
      busy={busy}
      onClose={onClose}
      title={kind === 'downtime' ? t('Schedule Downtime') : t('Add Operator Comment')}
      subtitle={
        kind === 'downtime'
          ? t('Select a host, service, group, or realm and submit directly to the monitoring engine.')
          : t('Select the target host or service and submit directly to the monitoring engine.')
      }
    >
      <form onSubmit={handleSubmit} className="space-y-4">
        <div className="space-y-1.5">
          <span className="block text-xs font-medium text-slate-700 dark:text-slate-300">
            {t('Target type')}
          </span>
          {kind === 'downtime' ? (
            <SegmentedControl<RecurringDowntimeTargetType>
              label={t('Target type')}
              value={effectiveTargetType}
              onChange={(next) => {
                setTargetType(next);
                setServiceDesc('');
                setServiceSearch('');
                setGroupTarget('');
                setGroupTargetSearch('');
                setIncludeServices(false);
                setPropagate(false);
                setValidationError('');
              }}
              segments={[
                { value: 'host', label: t('Host') },
                { value: 'service', label: t('Service') },
                { value: 'hostgroup', label: t('Hostgroup') },
                { value: 'servicegroup', label: t('Servicegroup') },
                { value: 'realm', label: t('Realm') },
              ]}
            />
          ) : (
            <SegmentedControl<ObjectType>
              label={t('Target type')}
              value={effectiveTargetType === 'service' ? 'service' : 'host'}
              onChange={(next) => {
                setTargetType(next);
                setServiceDesc('');
                setServiceSearch('');
                setValidationError('');
              }}
              segments={[
                { value: 'host', label: t('Host') },
                { value: 'service', label: t('Service') },
              ]}
            />
          )}
        </div>

        {isGroupMode ? (
          <div className="space-y-3">
            <div className="space-y-1">
              <label
                htmlFor="annotation-group-input"
                className="block text-xs font-medium text-slate-700 dark:text-slate-300"
              >
                {groupFieldLabel}
              </label>
              <FilterCombobox
                id="annotation-group-input"
                label={groupFieldLabel}
                placeholder={groupFieldPlaceholder}
                value={groupTarget}
                options={groupOptions}
                loading={filterValuesQuery.isFetching}
                onInputChange={(typed) => {
                  setGroupTargetSearch(typed);
                  setValidationError('');
                }}
                onChange={(val) => {
                  setGroupTarget(val);
                  setGroupTargetSearch(val);
                  setValidationError('');
                }}
                disabled={busy}
                className="w-full"
              />
            </div>

            {supportsIncludeServices(effectiveTargetType) && (
              <div className="space-y-2 rounded-lg border border-slate-200 bg-slate-50/70 p-3 dark:border-slate-800 dark:bg-slate-950/60">
                <label className="flex items-center gap-2 text-xs text-slate-700 dark:text-slate-300">
                  <input
                    type="checkbox"
                    checked={includeServices}
                    disabled={busy}
                    onChange={(e) => setIncludeServices(e.target.checked)}
                  />
                  <span>{t('Include services on matching hosts')}</span>
                </label>
                {supportsPropagate(effectiveTargetType) && (
                  <label className="flex items-center gap-2 text-xs text-slate-700 dark:text-slate-300">
                    <input
                      type="checkbox"
                      checked={propagate}
                      disabled={busy}
                      onChange={(e) => setPropagate(e.target.checked)}
                    />
                    <span>{t('Propagate to child hosts')}</span>
                  </label>
                )}
              </div>
            )}
          </div>
        ) : (
          <>
            <div className="space-y-1">
              <label
                htmlFor="annotation-host-input"
                className="block text-xs font-medium text-slate-700 dark:text-slate-300"
              >
                {t('Host')}
              </label>
              <FilterCombobox
                id="annotation-host-input"
                label={t('Target host')}
                placeholder={t('Select or enter host name…')}
                value={hostName}
                options={hostOptions}
                loading={hostsLoading}
                onInputChange={(typed) => {
                  setHostSearch(typed);
                  setValidationError('');
                }}
                onChange={(val) => {
                  setHostName(val);
                  setHostSearch(val);
                  setServiceDesc('');
                  setServiceSearch('');
                  setValidationError('');
                }}
                disabled={busy}
                className="w-full"
              />
            </div>

            {effectiveTargetType === 'service' && (
              <div className="space-y-1">
                <label
                  htmlFor="annotation-service-input"
                  className="block text-xs font-medium text-slate-700 dark:text-slate-300"
                >
                  {t('Service')}
                </label>
                <FilterCombobox
                  id="annotation-service-input"
                  label={t('Target service')}
                  placeholder={t('Select or enter service description…')}
                  value={serviceDesc}
                  options={serviceOptions}
                  loading={servicesLoading}
                  onInputChange={(typed) => {
                    setServiceSearch(typed);
                    setValidationError('');
                  }}
                  onChange={(val) => {
                    setServiceDesc(val);
                    setServiceSearch(val);
                    setValidationError('');
                  }}
                  disabled={busy || !effectiveHost}
                  className="w-full"
                />
              </div>
            )}
          </>
        )}

        {kind === 'downtime' && (
          <DowntimeWindowFields
            idPrefix="global-dt"
            durationPreset={durationPreset}
            customStart={customStart}
            customEnd={customEnd}
            onSelectPreset={(value) => {
              setDurationPreset(value);
              setValidationError('');
            }}
            onChangeCustomStart={(value) => {
              setCustomStart(value);
              setValidationError('');
            }}
            onChangeCustomEnd={(value) => {
              setCustomEnd(value);
              setValidationError('');
            }}
            disabled={busy}
          />
        )}

        <div>
          <label
            htmlFor="annotation-note"
            className="mb-1 block text-xs font-medium text-slate-700 dark:text-slate-300"
          >
            {kind === 'comment' ? t('Comment') : t('Note')}
          </label>
          <textarea
            id="annotation-note"
            rows={3}
            value={comment}
            disabled={busy}
            onChange={(e) => {
              setComment(e.target.value);
              setValidationError('');
            }}
            placeholder={t('Reason or ticket reference...')}
            className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm dark:border-slate-700 dark:bg-slate-950"
          />
        </div>

        {kind === 'comment' && (
          <label className="flex items-center gap-1.5 text-xs text-slate-700 dark:text-slate-300">
            <input
              type="checkbox"
              checked={persistent}
              disabled={busy}
              onChange={(e) => setPersistent(e.target.checked)}
            />{' '}
            {t('Persistent')}
          </label>
        )}

        {errMsg && (
          <div
            role="alert"
            className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-800 dark:text-rose-300"
          >
            {errMsg}
          </div>
        )}

        <div className="flex justify-end gap-2 pt-2">
          <button
            type="button"
            disabled={busy}
            onClick={onClose}
            className="rounded-lg border border-slate-300 px-3 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-100 disabled:opacity-50 dark:border-slate-700 dark:text-slate-300 dark:hover:bg-slate-800"
          >
            {t('Cancel')}
          </button>
          <button
            type="submit"
            disabled={busy}
            className="rounded-lg bg-sky-700 px-4 py-1.5 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
          >
            {busy ? t('Sending…') : t('Submit')}
          </button>
        </div>
      </form>
    </ModalDialog>
  );
};
