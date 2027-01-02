// SPDX-License-Identifier: AGPL-3.0-or-later

import type React from 'react';
import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { BellOff, ChevronDown } from 'lucide-react';
import { api } from '../api/client';
import { invalidateAfterCommand } from '../api/queryKeys';
import type { ObjectType } from '../api/types';
import { t } from '../i18n/i18n';
import {
  SNOOZE_PRESETS,
  buildSnoozeAckPayload,
  type SnoozePreset,
} from '../utils/triageShortcuts';

type SnoozeMenuSingleProps = {
  readonly objectType: ObjectType;
  readonly hostName: string;
  readonly serviceDesc?: string;
  readonly onSelectPreset?: undefined;
  readonly label?: string;
  readonly ariaLabel?: string;
  readonly pending?: boolean;
  readonly disabled?: boolean;
  readonly buttonClassName?: string;
  readonly onSuccess: (preset: SnoozePreset) => void;
  readonly onError: (err: unknown) => void;
};

type SnoozeMenuCustomProps = {
  readonly objectType?: undefined;
  readonly hostName?: undefined;
  readonly serviceDesc?: undefined;
  readonly onSelectPreset: (preset: SnoozePreset) => void;
  readonly label: string;
  readonly ariaLabel: string;
  readonly pending?: boolean;
  readonly disabled?: boolean;
  readonly buttonClassName?: string;
  readonly onSuccess?: undefined;
  readonly onError?: undefined;
};

type SnoozeMenuProps = SnoozeMenuSingleProps | SnoozeMenuCustomProps;

const DEFAULT_BUTTON_CLASS =
  'inline-flex items-center gap-1 rounded-lg border border-indigo-500/40 bg-indigo-500/10 px-2.5 py-1 text-[11px] font-medium text-indigo-800 dark:text-indigo-300 hover:bg-indigo-500/20 disabled:opacity-50';

const ESTIMATED_MENU_HEIGHT = 128;
const MENU_MIN_WIDTH = 148;
const VIEWPORT_MARGIN = 8;

interface MenuCoords {
  readonly top: number;
  readonly left: number;
}

function computeMenuCoords(rect: DOMRect): MenuCoords {
  const spaceBelow = window.innerHeight - rect.bottom;
  const openUp = spaceBelow < ESTIMATED_MENU_HEIGHT && rect.top > ESTIMATED_MENU_HEIGHT;
  const top = openUp
    ? Math.max(VIEWPORT_MARGIN, rect.top - ESTIMATED_MENU_HEIGHT - 4)
    : Math.min(window.innerHeight - VIEWPORT_MARGIN, rect.bottom + 4);
  const rightAlignedLeft = rect.right - MENU_MIN_WIDTH;
  const left = Math.max(
    VIEWPORT_MARGIN,
    Math.min(rightAlignedLeft, window.innerWidth - MENU_MIN_WIDTH - VIEWPORT_MARGIN),
  );
  return { top, left };
}

/**
 * Compact, keyboard-accessible 1-click Quick-Snooze dropdown (30m / 2h / 8h expiring ack).
 * Rendered via a body portal so virtualized transformed rows never clip or stack over it.
 * Callers must only render this for operators/admins (never for viewers).
 */
export const SnoozeMenu: React.FC<SnoozeMenuProps> = (props) => {
  const {
    disabled = false,
    buttonClassName = DEFAULT_BUTTON_CLASS,
    label,
    ariaLabel,
    pending = false,
  } = props;
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const [coords, setCoords] = useState<MenuCoords | null>(null);
  const containerRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);
  const menuId = useId();
  const targetLabel = props.hostName
    ? props.serviceDesc
      ? `${props.hostName} / ${props.serviceDesc}`
      : props.hostName
    : '';

  const mutation = useMutation({
    mutationFn: (preset: SnoozePreset) => {
      if (!props.objectType || !props.hostName) {
        return Promise.resolve({ ok: true });
      }
      return api.acknowledge(
        buildSnoozeAckPayload(
          {
            objectType: props.objectType,
            hostName: props.hostName,
            serviceDesc: props.serviceDesc,
          },
          preset,
          Date.now(),
        ),
      );
    },
    onSuccess: (_res, preset) => {
      void invalidateAfterCommand(qc);
      props.onSuccess?.(preset);
    },
    onError: (err) => {
      props.onError?.(err);
    },
  });

  useLayoutEffect(() => {
    if (!open || !triggerRef.current) return;
    setCoords(computeMenuCoords(triggerRef.current.getBoundingClientRect()));
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const onMouseDown = (e: MouseEvent) => {
      if (!(e.target instanceof Node)) return;
      if (containerRef.current?.contains(e.target)) return;
      if (menuRef.current?.contains(e.target)) return;
      setOpen(false);
    };
    const onViewportChange = () => setOpen(false);
    document.addEventListener('mousedown', onMouseDown);
    window.addEventListener('scroll', onViewportChange, true);
    window.addEventListener('resize', onViewportChange);
    return () => {
      document.removeEventListener('mousedown', onMouseDown);
      window.removeEventListener('scroll', onViewportChange, true);
      window.removeEventListener('resize', onViewportChange);
    };
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const first = menuRef.current?.querySelector<HTMLButtonElement>('[role="menuitem"]');
    first?.focus();
  }, [open]);

  const handleMenuKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      setOpen(false);
      triggerRef.current?.focus();
      return;
    }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      const items = menuRef.current
        ? Array.from(menuRef.current.querySelectorAll<HTMLButtonElement>('[role="menuitem"]'))
        : [];
      if (items.length === 0) return;
      const current = items.findIndex((el) => el === document.activeElement);
      const next =
        e.key === 'ArrowDown'
          ? (current + 1) % items.length
          : (current - 1 + items.length) % items.length;
      items[next]?.focus();
    }
  };

  const selectPreset = (preset: SnoozePreset) => {
    setOpen(false);
    if (props.onSelectPreset) {
      props.onSelectPreset(preset);
      return;
    }
    mutation.mutate(preset);
  };

  const isBusy = pending || mutation.isPending;

  const menuElement = open ? (
    <div
      ref={menuRef}
      id={menuId}
      role="menu"
      data-triage-menu-open="true"
      aria-label={t('Quick snooze duration')}
      onKeyDown={handleMenuKeyDown}
      style={
        coords
          ? { position: 'fixed', top: coords.top, left: coords.left, minWidth: MENU_MIN_WIDTH }
          : { position: 'fixed', top: 0, left: 0, minWidth: MENU_MIN_WIDTH }
      }
      className="z-50 rounded-xl border border-slate-200 bg-white p-1 shadow-xl dark:border-slate-700 dark:bg-slate-900"
    >
      {SNOOZE_PRESETS.map((preset) => (
        <button
          key={preset.id}
          type="button"
          role="menuitem"
          onClick={() => selectPreset(preset)}
          className="flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-xs text-slate-700 hover:bg-indigo-500/10 hover:text-indigo-700 dark:text-slate-200 dark:hover:bg-indigo-500/20 dark:hover:text-indigo-300"
        >
          <span>{t('Snooze {duration}', { duration: preset.label })}</span>
          <span className="font-mono text-[10px] text-slate-500 dark:text-slate-400">
            {preset.label}
          </span>
        </button>
      ))}
    </div>
  ) : null;

  return (
    <div ref={containerRef} className="relative inline-flex">
      <button
        ref={triggerRef}
        type="button"
        disabled={disabled || isBusy}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={ariaLabel ?? t('Quick snooze {name}', { name: targetLabel })}
        onClick={() => setOpen((prev) => !prev)}
        className={buttonClassName}
      >
        <BellOff className="h-3 w-3 shrink-0" aria-hidden="true" />
        <span>{isBusy ? t('Snoozing…') : (label ?? t('Snooze'))}</span>
        <ChevronDown className="h-3 w-3 shrink-0" aria-hidden="true" />
      </button>

      {menuElement && typeof document !== 'undefined'
        ? createPortal(menuElement, document.body)
        : menuElement}
    </div>
  );
};
