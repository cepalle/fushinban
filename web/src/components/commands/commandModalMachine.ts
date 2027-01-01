// SPDX-License-Identifier: AGPL-3.0-or-later

import { assertNever } from '../../utils/assertNever';
import {
  resolveDowntimePreset,
  toLocalDateTimeInput,
  validateFutureTimestamp,
  type CommandValidationResult,
  type DowntimeWindow,
} from '../../utils/commandBuilder';
import { type DisplayText, phrase } from '../../i18n/i18n';

export type CommandModalKind =
  | 'ack'
  | 'downtime'
  | 'comment'
  | 'passive'
  | 'custom_notification';

export type DowntimePresetId = '0.5' | '2' | '6' | '8' | '24' | 'custom';

export interface DowntimePresetOption {
  readonly id: DowntimePresetId;
  /** A duration, the same in every language, or a message. */
  readonly label: DisplayText;
}

export const DEFAULT_DOWNTIME_PRESETS: readonly DowntimePresetOption[] = [
  { id: '0.5', label: '30m' },
  { id: '2', label: '2h' },
  { id: '6', label: '6h' },
  { id: '24', label: '24h' },
  { id: 'custom', label: phrase('Custom') },
];

export const CONTACT_DOWNTIME_PRESETS: readonly DowntimePresetOption[] = [
  { id: '0.5', label: '30m' },
  { id: '2', label: '2h' },
  { id: '8', label: '8h' },
  { id: '24', label: '24h' },
  { id: 'custom', label: phrase('Custom') },
];

export interface CurrentAck {
  readonly author?: string;
  readonly comment?: string;
}

/** Reads the acknowledgement in force from the state of a host, a service or a problem. */
export function currentAckOf(status: {
  acknowledged: boolean;
  ack_author?: string;
  ack_comment?: string;
}): CurrentAck | undefined {
  return status.acknowledged
    ? { author: status.ack_author, comment: status.ack_comment }
    : undefined;
}

export type CommandModalModel =
  | { readonly tag: 'closed' }
  | {
      readonly tag: 'ack';
      readonly comment: string;
      readonly sticky: boolean;
      readonly persistent: boolean;
      readonly notify: boolean;
      /** Bulk: also acknowledge the objects that already are. */
      readonly includeAcknowledged: boolean;
      readonly ackExpire: string;
      readonly validationError: DisplayText;
    }
  | {
      readonly tag: 'downtime';
      readonly comment: string;
      readonly durationPreset: DowntimePresetId;
      readonly customStart: string;
      readonly customEnd: string;
      readonly validationError: DisplayText;
    }
  | {
      readonly tag: 'comment';
      readonly comment: string;
      readonly persistent: boolean;
      readonly validationError: DisplayText;
    }
  | {
      readonly tag: 'custom_notification';
      readonly comment: string;
      readonly broadcast: boolean;
      readonly forced: boolean;
      readonly validationError: DisplayText;
    }
  | {
      readonly tag: 'passive';
      readonly exitCode: number;
      readonly output: string;
      readonly perfRaw: string;
      readonly validationError: DisplayText;
    };

export type CommandModalMsg =
  | {
      readonly type: 'open';
      readonly kind: CommandModalKind;
      readonly nowMs: number;
      readonly alreadyAcknowledged?: boolean;
    }
  | { readonly type: 'close' }
  | { readonly type: 'set_comment'; readonly value: string }
  | { readonly type: 'set_sticky'; readonly value: boolean }
  | { readonly type: 'set_persistent'; readonly value: boolean }
  | { readonly type: 'set_notify'; readonly value: boolean }
  | { readonly type: 'set_include_acknowledged'; readonly value: boolean }
  | { readonly type: 'set_ack_expire'; readonly value: string }
  | { readonly type: 'set_duration_preset'; readonly value: DowntimePresetId }
  | { readonly type: 'set_custom_start'; readonly value: string }
  | { readonly type: 'set_custom_end'; readonly value: string }
  | { readonly type: 'set_broadcast'; readonly value: boolean }
  | { readonly type: 'set_forced'; readonly value: boolean }
  | { readonly type: 'set_exit_code'; readonly value: number }
  | { readonly type: 'set_output'; readonly value: string }
  | { readonly type: 'set_perf_raw'; readonly value: string }
  | { readonly type: 'set_validation_error'; readonly error: DisplayText };

export type CommandModalSubmission =
  | {
      readonly kind: 'ack';
      readonly comment: string;
      readonly sticky: boolean;
      readonly persistent: boolean;
      readonly notify: boolean;
      readonly includeAcknowledged: boolean;
      readonly expireAt?: string;
    }
  | {
      readonly kind: 'downtime';
      readonly comment: string;
      readonly window: DowntimeWindow;
    }
  | {
      readonly kind: 'comment';
      readonly content: string;
      readonly persistent: boolean;
    }
  | {
      readonly kind: 'custom_notification';
      readonly comment: string;
      readonly broadcast: boolean;
      readonly forced: boolean;
    }
  | {
      readonly kind: 'passive';
      readonly exitCode: number;
      readonly output: string;
      readonly perfRaw?: string;
    };

/** The contacts were told of the first acknowledgement: a second one stays silent unless asked. */
export function createCommandModalModel(
  kind: CommandModalKind | null,
  nowMs: number,
  alreadyAcknowledged = false,
): CommandModalModel {
  if (kind === null) {
    return { tag: 'closed' };
  }
  switch (kind) {
    case 'ack':
      return {
        tag: 'ack',
        comment: '',
        sticky: true,
        persistent: false,
        notify: !alreadyAcknowledged,
        includeAcknowledged: false,
        ackExpire: '',
        validationError: '',
      };
    case 'downtime':
      return {
        tag: 'downtime',
        comment: '',
        durationPreset: '2',
        customStart: toLocalDateTimeInput(nowMs),
        customEnd: toLocalDateTimeInput(nowMs + 2 * 3600 * 1000),
        validationError: '',
      };
    case 'comment':
      return {
        tag: 'comment',
        comment: '',
        persistent: false,
        validationError: '',
      };
    case 'custom_notification':
      return {
        tag: 'custom_notification',
        comment: '',
        broadcast: false,
        forced: false,
        validationError: '',
      };
    case 'passive':
      return {
        tag: 'passive',
        exitCode: 0,
        output: 'OK - manual passive result',
        perfRaw: '',
        validationError: '',
      };
    default:
      return assertNever(kind, 'CommandModalKind');
  }
}

export function updateCommandModal(
  model: CommandModalModel,
  msg: CommandModalMsg,
): CommandModalModel {
  switch (msg.type) {
    case 'open':
      return createCommandModalModel(msg.kind, msg.nowMs, msg.alreadyAcknowledged);
    case 'close':
      return model.tag === 'closed' ? model : { tag: 'closed' };
    case 'set_comment':
      if (model.tag === 'closed' || model.tag === 'passive') return model;
      return { ...model, comment: msg.value, validationError: '' };
    case 'set_sticky':
      return model.tag === 'ack' ? { ...model, sticky: msg.value } : model;
    case 'set_persistent':
      return model.tag === 'ack' || model.tag === 'comment'
        ? { ...model, persistent: msg.value }
        : model;
    case 'set_notify':
      return model.tag === 'ack' ? { ...model, notify: msg.value } : model;
    case 'set_include_acknowledged':
      return model.tag === 'ack' ? { ...model, includeAcknowledged: msg.value } : model;
    case 'set_ack_expire':
      return model.tag === 'ack'
        ? { ...model, ackExpire: msg.value, validationError: '' }
        : model;
    case 'set_duration_preset':
      return model.tag === 'downtime'
        ? { ...model, durationPreset: msg.value, validationError: '' }
        : model;
    case 'set_custom_start':
      return model.tag === 'downtime'
        ? { ...model, customStart: msg.value, validationError: '' }
        : model;
    case 'set_custom_end':
      return model.tag === 'downtime'
        ? { ...model, customEnd: msg.value, validationError: '' }
        : model;
    case 'set_broadcast':
      return model.tag === 'custom_notification' ? { ...model, broadcast: msg.value } : model;
    case 'set_forced':
      return model.tag === 'custom_notification' ? { ...model, forced: msg.value } : model;
    case 'set_exit_code':
      return model.tag === 'passive' ? { ...model, exitCode: msg.value } : model;
    case 'set_output':
      return model.tag === 'passive'
        ? { ...model, output: msg.value, validationError: '' }
        : model;
    case 'set_perf_raw':
      return model.tag === 'passive' ? { ...model, perfRaw: msg.value } : model;
    case 'set_validation_error':
      return model.tag === 'closed' ? model : { ...model, validationError: msg.error };
    default:
      return assertNever(msg, 'CommandModalMsg');
  }
}

export function validateCommandModalSubmission(
  model: CommandModalModel,
  nowMs: number,
  defaults?: { readonly ackComment?: string; readonly downtimeComment?: string },
): CommandValidationResult<CommandModalSubmission> {
  switch (model.tag) {
    case 'closed':
      return { ok: false, error: phrase('No command modal is active.') };
    case 'ack': {
      const expireTrimmed = model.ackExpire.trim();
      if (expireTrimmed) {
        const res = validateFutureTimestamp(expireTrimmed, nowMs);
        if (!res.ok) return res;
      }
      const note = model.comment.trim() || defaults?.ackComment || 'Acknowledged via NOC console';
      return {
        ok: true,
        value: {
          kind: 'ack',
          comment: note,
          sticky: model.sticky,
          persistent: model.persistent,
          notify: model.notify,
          includeAcknowledged: model.includeAcknowledged,
          ...(expireTrimmed ? { expireAt: expireTrimmed } : {}),
        },
      };
    }
    case 'downtime': {
      const windowRes = resolveDowntimePreset(
        model.durationPreset,
        model.customStart,
        model.customEnd,
        nowMs,
      );
      if (!windowRes.ok) return windowRes;
      return {
        ok: true,
        value: {
          kind: 'downtime',
          comment: model.comment.trim() || defaults?.downtimeComment || 'Scheduled maintenance',
          window: windowRes.value,
        },
      };
    }
    case 'comment': {
      const trimmed = model.comment.trim();
      if (!trimmed) {
        return { ok: false, error: phrase('Comment text is required.') };
      }
      return {
        ok: true,
        value: {
          kind: 'comment',
          content: model.comment,
          persistent: model.persistent,
        },
      };
    }
    case 'custom_notification': {
      const trimmed = model.comment.trim();
      if (!trimmed) {
        return { ok: false, error: phrase('Comment is required for custom notifications.') };
      }
      return {
        ok: true,
        value: {
          kind: 'custom_notification',
          comment: model.comment,
          broadcast: model.broadcast,
          forced: model.forced,
        },
      };
    }
    case 'passive': {
      const trimmed = model.output.trim();
      if (!trimmed) {
        return { ok: false, error: phrase('Output is required for passive check results.') };
      }
      return {
        ok: true,
        value: {
          kind: 'passive',
          exitCode: model.exitCode,
          output: model.output,
          ...(model.perfRaw ? { perfRaw: model.perfRaw } : {}),
        },
      };
    }
    default:
      return assertNever(model, 'CommandModalModel');
  }
}
