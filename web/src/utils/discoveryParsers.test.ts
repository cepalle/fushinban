// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { phrase, show } from '../i18n/i18n';
import {
  DEFAULT_INVENTORY_JSON,
  TCP_PORT_PROFILES,
  discoveryHostKey,
  filterGeneratedCfgByHosts,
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

  it('defines valid TCP port profiles and filters generated .cfg blocks by selected hosts', () => {
    for (const profile of TCP_PORT_PROFILES) {
      const parsed = parsePorts(profile.ports);
      expect(parsed.error).toBeUndefined();
      expect((parsed.ports ?? []).length).toBeGreaterThan(0);
    }

    const results = [
      { address: '10.0.0.1', hostname: 'web-01', open_ports: [80] },
      { address: '10.0.0.2', hostname: 'db-01', open_ports: [5432] },
    ];
    const cfg = [
      '# Auto-generated discovery config',
      '',
      'define host {',
      '  host_name web-01',
      '  address 10.0.0.1',
      '}',
      '',
      'define service {',
      '  host_name web-01',
      '  service_description HTTP',
      '}',
      '',
      'define host {',
      '  host_name db-01',
      '  address 10.0.0.2',
      '}',
    ].join('\n');

    const allKeys = new Set(results.map(discoveryHostKey));
    expect(filterGeneratedCfgByHosts(cfg, results, allKeys)).toBe(cfg);
    expect(filterGeneratedCfgByHosts(cfg, results, new Set())).toBe('');

    const firstResult = results[0];
    if (!firstResult) throw new Error('Expected first discovery result');
    const onlyWeb = filterGeneratedCfgByHosts(cfg, results, new Set([discoveryHostKey(firstResult)]));
    expect(onlyWeb).toContain('# Auto-generated discovery config');
    expect(onlyWeb).toContain('host_name web-01');
    expect(onlyWeb).toContain('service_description HTTP');
    expect(onlyWeb).not.toContain('host_name db-01');
  });

  it('matches duplicate hostnames (web vs web-10-0-0-2) strictly by config_host_name for hosts and services', () => {
    const duplicateResults = [
      { address: '10.0.0.1', hostname: 'web', config_host_name: 'web', open_ports: [80] },
      { address: '10.0.0.2', hostname: 'web', config_host_name: 'web-10-0-0-2', open_ports: [443] },
    ];
    const cfg = [
      '# Auto-generated discovery config',
      '',
      'define command {',
      '  command_name check_http_url',
      '  command_line builtin://check_http',
      '}',
      '',
      'define host {',
      '  use generic-host',
      '  host_name web',
      '  address 10.0.0.1',
      '}',
      '',
      'define service {',
      '  use generic-service',
      '  host_name web',
      '  service_description HTTP',
      '}',
      '',
      'define host {',
      '  use generic-host',
      '  host_name web-10-0-0-2',
      '  address 10.0.0.2',
      '}',
      '',
      'define service {',
      '  use generic-service',
      '  host_name web-10-0-0-2',
      '  service_description HTTPS',
      '}',
    ].join('\n');

    const [firstHost, secondHost] = duplicateResults;
    if (!firstHost || !secondHost) throw new Error('Expected two duplicate discovery results');

    // Selecting ONLY the disambiguated second host keeps web-10-0-0-2 + HTTPS and drops web + HTTP
    const onlySecond = filterGeneratedCfgByHosts(
      cfg,
      duplicateResults,
      new Set([discoveryHostKey(secondHost)]),
    );
    expect(onlySecond).toContain('command_name check_http_url');
    expect(onlySecond).toContain('host_name web-10-0-0-2');
    expect(onlySecond).toContain('service_description HTTPS');
    expect(onlySecond).not.toMatch(/host_name\s+web\b(?!-10-0-0-2)/);
    expect(onlySecond).not.toContain('service_description HTTP\n');
    expect(onlySecond).not.toContain('address 10.0.0.1');

    // Selecting ONLY the first host keeps web + HTTP and drops web-10-0-0-2 + HTTPS
    const onlyFirst = filterGeneratedCfgByHosts(
      cfg,
      duplicateResults,
      new Set([discoveryHostKey(firstHost)]),
    );
    expect(onlyFirst).toContain('host_name web');
    expect(onlyFirst).toContain('service_description HTTP');
    expect(onlyFirst).not.toContain('web-10-0-0-2');
    expect(onlyFirst).not.toContain('service_description HTTPS');

    // Legacy saved runs without config_host_name fall back to sanitized hostname + dedup suffix
    const legacyResults = [
      { address: '10.0.0.1', hostname: 'web', open_ports: [80] },
      { address: '10.0.0.2', hostname: 'web', open_ports: [443] },
    ];
    const [, legacySecond] = legacyResults;
    if (!legacySecond) throw new Error('Expected second legacy discovery result');
    const legacyOnlySecond = filterGeneratedCfgByHosts(
      cfg,
      legacyResults,
      new Set([discoveryHostKey(legacySecond)]),
    );
    expect(legacyOnlySecond).toContain('host_name web-10-0-0-2');
    expect(legacyOnlySecond).toContain('service_description HTTPS');
    expect(legacyOnlySecond).not.toContain('address 10.0.0.1');
  });
});
