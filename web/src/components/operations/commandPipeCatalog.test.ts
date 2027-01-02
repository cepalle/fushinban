// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import { COMMAND_PIPE_CATALOG, filterCommandPipeCatalog } from './commandPipeCatalog';

describe('commandPipeCatalog', () => {
  it('returns the full catalog when search is empty and filters by keyword', () => {
    expect(filterCommandPipeCatalog('')).toHaveLength(COMMAND_PIPE_CATALOG.length);
    const downtimeCmds = filterCommandPipeCatalog('DOWNTIME');
    expect(downtimeCmds.length).toBeGreaterThanOrEqual(3);
    expect(downtimeCmds.every((entry) => entry.command.includes('DOWNTIME'))).toBe(true);

    const contactCmds = filterCommandPipeCatalog('contact');
    expect(contactCmds.some((entry) => entry.command === 'SCHEDULE_CONTACT_DOWNTIME')).toBe(true);
  });

  it('generates timestamped command templates for every catalog entry', () => {
    for (const entry of COMMAND_PIPE_CATALOG) {
      const built = entry.buildTemplate(1_700_000_000);
      expect(built.startsWith(`[1700000000] ${entry.command};`)).toBe(true);
    }
  });
});
