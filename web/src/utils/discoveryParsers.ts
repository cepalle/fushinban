// SPDX-License-Identifier: AGPL-3.0-or-later

import { z } from 'zod';
import type { InventoryAsset } from '../api/enterprise';
import { type DisplayText, type Phrase, phrase } from '../i18n/i18n';

export const DEFAULT_PORTS = '80,443,5432,6379,8090';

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
