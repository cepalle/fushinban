// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { phrase, show } from '../i18n/i18n';
import {
  DEFAULT_INVENTORY_JSON,
  parseInventoryAssetsJson,
  parsePorts,
} from './discoveryParsers';

describe('discoveryParsers', () => {
  it('parses comma/whitespace-separated ports, deduplicates, and rejects invalid/out-of-range ports', () => {
    expect(parsePorts('')).toEqual({ ports: undefined });
    expect(parsePorts('   ')).toEqual({ ports: undefined });
    expect(parsePorts('80, 443 80, 5432')).toEqual({ ports: [80, 443, 5432] });
    expect(parsePorts('80,abc')).toEqual({ error: phrase('Invalid port value: "{port}"', { port: 'abc' }) });
    expect(parsePorts('0')).toEqual({ error: phrase('Port out of range (1-65535): {port}', { port: 0 }) });
    expect(parsePorts('70000')).toEqual({ error: phrase('Port out of range (1-65535): {port}', { port: 70000 }) });
  });

  it('validates inventory assets JSON strictly with Zod', () => {
    const okDefault = parseInventoryAssetsJson(DEFAULT_INVENTORY_JSON);
    expect(okDefault.ok).toBe(true);
    if (okDefault.ok) {
      expect(okDefault.assets).toEqual([
        { host_name: 'app-01', address: '10.0.1.25', os: 'Ubuntu Linux', open_ports: [22, 443] },
      ]);
    }

    const badSyntax = parseInventoryAssetsJson('{not valid json');
    expect(badSyntax.ok).toBe(false);
    if (!badSyntax.ok) {
      expect(show(badSyntax.error)).toMatch(/Invalid JSON/i);
    }

    const notArray = parseInventoryAssetsJson('{"host_name":"a","address":"1.2.3.4"}');
    expect(notArray).toEqual({
      ok: false,
      error: phrase('Provide a non-empty JSON array of assets.'),
    });

    const emptyArray = parseInventoryAssetsJson('[]');
    expect(emptyArray).toEqual({
      ok: false,
      error: phrase('Provide a non-empty JSON array of assets.'),
    });

    const missingAddress = parseInventoryAssetsJson('[{"host_name":"app-01"}]');
    expect(missingAddress.ok).toBe(false);
    if (!missingAddress.ok) {
      expect(missingAddress.error).toContain('address');
    }

    const badPort = parseInventoryAssetsJson(
      '[{"host_name":"app-01","address":"10.0.0.1","open_ports":[99999]}]',
    );
    expect(badPort.ok).toBe(false);
    if (!badPort.ok) {
      expect(badPort.error).toContain('open_ports');
    }
  });
});
