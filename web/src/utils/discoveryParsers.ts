// SPDX-License-Identifier: AGPL-3.0-or-later

import { z } from 'zod';
import type { InventoryAsset } from '../api/enterprise';
import type { DiscoveryHostResult } from '../api/types';
import { type DisplayText, type Message, type Phrase, msg, phrase } from '../i18n/i18n';

export const DEFAULT_PORTS = '80,443,5432,6379,8090';

export interface TcpPortProfile {
  readonly id: 'web' | 'linux' | 'databases' | 'windows';
  readonly label: Message;
  readonly ports: string;
}

export const TCP_PORT_PROFILES: readonly TcpPortProfile[] = [
  { id: 'web', label: msg('Web'), ports: '80,443,8080,8443' },
  { id: 'linux', label: msg('Linux / Infra'), ports: '22,80,443,161,8090,9100' },
  { id: 'databases', label: msg('Databases'), ports: '3306,5432,6379,27017' },
  { id: 'windows', label: msg('Windows'), ports: '135,139,445,3389,5985,5986' },
];

export function discoveryHostKey(
  host: Pick<DiscoveryHostResult, 'address' | 'hostname' | 'config_host_name'>,
): string {
  const name = host.config_host_name?.trim() || host.hostname;
  return `${host.address}-${name}`;
}

function sanitizeConfigHostName(raw: string): string {
  return raw.trim().replace(/[^a-zA-Z0-9._-]+/g, '');
}

/**
 * Resolves the Nagios/Shinken `host_name` generated for a discovery result.
 * Uses `result.config_host_name` strictly when present; falls back to the
 * sanitized hostname (with legacy duplicate disambiguation) only when
 * `config_host_name` is absent on legacy saved runs.
 */
export function resolveDiscoveryConfigHostName(
  host: Pick<DiscoveryHostResult, 'address' | 'hostname' | 'config_host_name'>,
  usedNames?: Set<string>,
): string {
  const explicit = host.config_host_name?.trim();
  if (explicit) {
    const normalized = explicit.toLowerCase();
    usedNames?.add(normalized);
    return normalized;
  }

  const ipSuffix = host.address.trim().replace(/[.:]/g, '-');
  let base = sanitizeConfigHostName(host.hostname);
  if (!base) {
    base = ipSuffix ? `host-${ipSuffix}` : '';
  }
  let candidate = base.toLowerCase();
  if (candidate && usedNames?.has(candidate)) {
    const suffixed = ipSuffix ? `${candidate}-${ipSuffix.toLowerCase()}` : candidate;
    if (!usedNames.has(suffixed)) {
      candidate = suffixed;
    } else {
      let n = 2;
      while (usedNames.has(`${suffixed}-${n}`)) {
        n += 1;
      }
      candidate = `${suffixed}-${n}`;
    }
  }
  if (candidate) usedNames?.add(candidate);
  return candidate;
}

interface ParsedCfgSegment {
  readonly kind: 'header' | 'block';
  readonly text: string;
  readonly hostNames: readonly string[];
}

function parseGeneratedCfgSegments(cfg: string): ParsedCfgSegment[] {
  const lines = cfg.replace(/\r\n/g, '\n').split('\n');
  const segments: ParsedCfgSegment[] = [];
  let pendingComments: string[] = [];
  let inBlock = false;
  let blockLines: string[] = [];
  let hostNames: string[] = [];

  const extractInlineProps = (text: string) => {
    const hostMatches = text.matchAll(/\bhost_name\s+([^\s};#]+)/g);
    for (const m of hostMatches) {
      const raw = (m[1] ?? '').trim();
      if (raw) {
        for (const h of raw.split(',')) {
          const clean = h.trim().toLowerCase();
          if (clean && !hostNames.includes(clean)) hostNames.push(clean);
        }
      }
    }
  };

  const flushBlock = () => {
    const text = [...pendingComments, ...blockLines].join('\n');
    segments.push({
      kind: 'block',
      text,
      hostNames: [...hostNames],
    });
    pendingComments = [];
    blockLines = [];
    hostNames = [];
    inBlock = false;
  };

  for (const line of lines) {
    const trimmed = line.trim();
    if (!inBlock) {
      if (trimmed === '') {
        if (pendingComments.length > 0 && segments.length === 0) {
          segments.push({ kind: 'header', text: pendingComments.join('\n'), hostNames: [] });
          pendingComments = [];
        }
        continue;
      }
      if (trimmed.startsWith('#') || trimmed.startsWith(';')) {
        pendingComments.push(line);
        continue;
      }
      if (/^define\s+[a-zA-Z0-9_-]+\s*\{/.test(trimmed)) {
        inBlock = true;
        blockLines = [line];
        extractInlineProps(trimmed);
        if (trimmed.includes('}')) {
          flushBlock();
        }
        continue;
      }
      pendingComments.push(line);
      continue;
    }

    blockLines.push(line);
    if (!trimmed.startsWith('#') && !trimmed.startsWith(';')) {
      const hostMatch = trimmed.match(/^host_name\s+(.+?)(?:\s*[#;].*)?$/);
      if (hostMatch?.[1]) {
        for (const h of hostMatch[1].split(',')) {
          const clean = h.trim().toLowerCase();
          if (clean && !hostNames.includes(clean)) hostNames.push(clean);
        }
      }
    }
    if (trimmed.includes('}')) {
      flushBlock();
    }
  }

  if (inBlock && blockLines.length > 0) {
    flushBlock();
  }
  if (pendingComments.length > 0) {
    segments.push({ kind: 'header', text: pendingComments.join('\n'), hostNames: [] });
  }
  return segments;
}

/**
 * Filters a discovery run's `generated_cfg` down to only the selected hosts.
 * Matches strictly on each selected result's `config_host_name` (falling back
 * to the sanitized hostname only on legacy runs without `config_host_name`).
 * When all discovered hosts are selected, returns `generatedCfg` verbatim.
 */
export function filterGeneratedCfgByHosts(
  generatedCfg: string,
  allResults: readonly DiscoveryHostResult[],
  selectedKeys: ReadonlySet<string>,
): string {
  if (!generatedCfg || allResults.length === 0) return generatedCfg;
  if (selectedKeys.size === 0) return '';
  if (allResults.every((host) => selectedKeys.has(discoveryHostKey(host)))) {
    return generatedCfg;
  }

  const usedNames = new Set<string>();
  for (const host of allResults) {
    const explicit = host.config_host_name?.trim();
    if (explicit) usedNames.add(explicit.toLowerCase());
  }

  const allowedHostNames = new Set<string>();
  for (const host of allResults) {
    const resolvedName = resolveDiscoveryConfigHostName(host, usedNames);
    if (selectedKeys.has(discoveryHostKey(host)) && resolvedName) {
      allowedHostNames.add(resolvedName);
    }
  }

  const segments = parseGeneratedCfgSegments(generatedCfg);
  const kept: string[] = [];
  for (const seg of segments) {
    if (seg.kind === 'header') {
      kept.push(seg.text);
      continue;
    }
    if (seg.hostNames.length === 0) {
      kept.push(seg.text);
      continue;
    }
    if (seg.hostNames.some((h) => allowedHostNames.has(h))) {
      kept.push(seg.text);
    }
  }

  return kept.length > 0 ? `${kept.join('\n\n')}\n` : '';
}

export const DEFAULT_INVENTORY_JSON = JSON.stringify(
  [{ host_name: 'app-01', address: '10.0.1.25', os: 'Ubuntu Linux', open_ports: [22, 443] }],
  null,
  2,
);

const PortNumberSchema = z.number().int().min(1).max(65535);

export const InventoryAssetSchema = z.looseObject({
  host_name: z.string().trim().min(1, 'host_name is required'),
  address: z.string().trim().min(1, 'address is required'),
  open_ports: z.array(PortNumberSchema).optional(),
  os: z.string().optional(),
  banner: z.string().optional(),
  http_title: z.string().optional(),
  realm: z.string().optional(),
  groups: z.array(z.string()).optional(),
  services: z.array(z.string()).optional(),
});

export const InventoryAssetsSchema = z
  .array(InventoryAssetSchema)
  .min(1, 'Provide a non-empty JSON array of assets.');

type _AssertInventoryAssetAligned =
  z.output<typeof InventoryAssetSchema> extends InventoryAsset ? true : never;
export type InventoryAssetSchemaVerified = _AssertInventoryAssetAligned;

export interface ParsePortsResult {
  readonly ports?: number[];
  readonly error?: Phrase;
}

export function parsePorts(raw: string): ParsePortsResult {
  const trimmed = raw.trim();
  if (!trimmed) return { ports: undefined };
  const parts = trimmed.split(/[,\s]+/).filter(Boolean);
  const parsed: number[] = [];
  for (const part of parts) {
    if (!/^\d+$/.test(part)) {
      return { error: phrase('Invalid port value: "{port}"', { port: part }) };
    }
    const n = Number(part);
    if (n < 1 || n > 65535) {
      return { error: phrase('Port out of range (1-65535): {port}', { port: n }) };
    }
    if (!parsed.includes(n)) parsed.push(n);
  }
  return { ports: parsed };
}

export type ParseInventoryAssetsResult =
  | { readonly ok: true; readonly assets: InventoryAsset[] }
  | { readonly ok: false; readonly error: DisplayText };

export function parseInventoryAssetsJson(raw: string): ParseInventoryAssetsResult {
  let decoded: unknown;
  try {
    decoded = JSON.parse(raw);
  } catch (err) {
    return {
      ok: false,
      error: err instanceof Error ? phrase('Invalid JSON: {error}', { error: err.message }) : phrase('Invalid JSON payload.'),
    };
  }

  if (!Array.isArray(decoded) || decoded.length === 0) {
    return {
      ok: false,
      error: phrase('Provide a non-empty JSON array of assets.'),
    };
  }

  const parsed = InventoryAssetsSchema.safeParse(decoded);
  if (!parsed.success) {
    const summary = parsed.error.issues
      .slice(0, 3)
      .map((issue) => {
        const loc = issue.path.length > 0 ? `asset[${issue.path.join('.')}]` : 'assets';
        return `${loc}: ${issue.message}`;
      })
      .join('; ');
    return {
      ok: false,
      error: summary || phrase('Invalid inventory assets JSON.'),
    };
  }

  return { ok: true, assets: parsed.data };
}
