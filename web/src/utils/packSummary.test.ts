// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import type { PackManifest } from '../api/types';
import { packInstallPath, renderPackCombinedCfg, summarizePackFiles } from './packSummary';

describe('packSummary', () => {
  it('counts commands, templates (register 0), services, hosts, discovery rules, and triggers', () => {
    const files: Record<string, string> = {
      'commands.cfg': `
# comment define command { }
define command {
  command_name check_http_pack
  command_line builtin://check_http -H $HOSTADDRESS$
}
define command { command_name check_tls }
`,
      'templates.cfg': `
define host {
  name pack-web-host
  register 0
}
define service {
  name pack-web-service
  register 0
}
define service {
  host_name web-01
  service_description HTTP
}
`,
      'discovery.cfg': `
define discoveryrule {
  name detect-http
  matches_ports 80,443
}
`,
      'triggers.cfg': `
define fushinban_trigger {
  trigger_name http_slow
}
`,
    };

    expect(summarizePackFiles(files)).toEqual({
      commands: 2,
      templates: 2,
      services: 1,
      hosts: 0,
      discoveryrules: 1,
      triggers: 1,
      other: 0,
      total: 7,
    });
    expect(summarizePackFiles(undefined).total).toBe(0);
  });

  it('renders combined pack .cfg matching backend section ordering and path convention', () => {
    const pack: PackManifest = {
      name: 'http',
      version: '1.2.0',
      description: 'HTTP checks',
      category: 'web',
      installed: true,
      files: {
        'extra.cfg': 'define hostgroup { hostgroup_name web }',
        'templates.cfg': 'define host { name http-host\n register 0 }',
        'commands.cfg': 'define command { command_name check_http }',
      },
    };

    expect(packInstallPath('http')).toBe('packs/pack-http.cfg');
    const rendered = renderPackCombinedCfg(pack);
    expect(rendered).toContain('# Fushinban Monitoring Pack: http (v1.2.0)');
    expect(rendered.indexOf('# --- commands.cfg ---')).toBeLessThan(
      rendered.indexOf('# --- templates.cfg ---'),
    );
    expect(rendered.indexOf('# --- templates.cfg ---')).toBeLessThan(
      rendered.indexOf('# --- extra.cfg ---'),
    );
  });
});
