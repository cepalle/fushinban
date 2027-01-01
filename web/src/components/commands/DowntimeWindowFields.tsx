// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import {
  DEFAULT_DOWNTIME_PRESETS,
  type DowntimePresetId,
  type DowntimePresetOption,
} from './commandModalMachine';
import { show, t } from '../../i18n/i18n';

interface DowntimePresetButtonsProps {
  durationPreset: DowntimePresetId;
  onSelectPreset: (preset: DowntimePresetId) => void;
  presets?: readonly DowntimePresetOption[];
  groupAriaLabel?: string;
  disabled?: boolean;
}

export const DowntimePresetButtons: React.FC<DowntimePresetButtonsProps> = ({
  durationPreset,
  onSelectPreset,
  presets = DEFAULT_DOWNTIME_PRESETS,
  groupAriaLabel = t('Downtime duration'),
  disabled = false,
}) => {
  return (
    <div
      className="flex flex-wrap gap-2"
      role="group"
      aria-label={groupAriaLabel}
    >
      {presets.map((p) => {
        const active = durationPreset === p.id;
        const cls = active
          ? 'border-sky-500 bg-sky-500/15 text-sky-700 dark:text-sky-300'
          : 'border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-600 dark:text-slate-300';
        return (
          <button
            key={p.id}
            type="button"
            aria-pressed={active}
            disabled={disabled}
            onClick={() => onSelectPreset(p.id)}
            className={`rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors disabled:opacity-50 ${cls}`}
          >
            {show(p.label)}
          </button>
        );
      })}
    </div>
  );
};

interface DowntimeCustomRangeInputsProps {
  idPrefix: string;
  customStart: string;
  customEnd: string;
  onChangeCustomStart: (value: string) => void;
  onChangeCustomEnd: (value: string) => void;
  disabled?: boolean;
}

export const DowntimeCustomRangeInputs: React.FC<DowntimeCustomRangeInputsProps> = ({
  idPrefix,
  customStart,
  customEnd,
  onChangeCustomStart,
  onChangeCustomEnd,
  disabled = false,
}) => {
  const labelClass = 'mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300';
  const inputClass =
    'w-full rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 py-2 font-mono text-xs focus:border-sky-500 focus:outline-none';

  return (
    <div className="grid grid-cols-1 gap-3 pt-1 sm:grid-cols-2">
      <div>
        <label htmlFor={`${idPrefix}-start`} className={labelClass}>
          {t('Start Time')}
        </label>
        <input
          id={`${idPrefix}-start`}
          type="datetime-local"
          value={customStart}
          onChange={(e) => onChangeCustomStart(e.target.value)}
          disabled={disabled}
          className={inputClass}
        />
      </div>
      <div>
        <label htmlFor={`${idPrefix}-end`} className={labelClass}>
          {t('End Time')}
        </label>
        <input
          id={`${idPrefix}-end`}
          type="datetime-local"
          value={customEnd}
          onChange={(e) => onChangeCustomEnd(e.target.value)}
          disabled={disabled}
          className={inputClass}
        />
      </div>
    </div>
  );
};

interface DowntimeWindowFieldsProps extends DowntimePresetButtonsProps {
  idPrefix: string;
  customStart: string;
  customEnd: string;
  onChangeCustomStart: (value: string) => void;
  onChangeCustomEnd: (value: string) => void;
}

/**
 * Shared downtime duration selector (preset buttons + custom datetime range inputs)
 * reused across CommandModal, BulkActionModal, and ContactDowntimesSection.
 */
export const DowntimeWindowFields: React.FC<DowntimeWindowFieldsProps> = ({
  idPrefix,
  durationPreset,
  customStart,
  customEnd,
  onSelectPreset,
  onChangeCustomStart,
  onChangeCustomEnd,
  presets = DEFAULT_DOWNTIME_PRESETS,
  groupAriaLabel = t('Downtime duration'),
  disabled = false,
}) => {
  return (
    <div className="space-y-2">
      <span className="mb-1 block text-xs font-medium text-slate-600 dark:text-slate-300">
        {t('Duration')}
      </span>
      <DowntimePresetButtons
        durationPreset={durationPreset}
        onSelectPreset={onSelectPreset}
        presets={presets}
        groupAriaLabel={groupAriaLabel}
        disabled={disabled}
      />
      {durationPreset === 'custom' && (
        <DowntimeCustomRangeInputs
          idPrefix={idPrefix}
          customStart={customStart}
          customEnd={customEnd}
          onChangeCustomStart={onChangeCustomStart}
          onChangeCustomEnd={onChangeCustomEnd}
          disabled={disabled}
          />
      )}
    </div>
  );
};
