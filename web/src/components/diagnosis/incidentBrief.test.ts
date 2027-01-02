// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import {
  diagnosisOf,
  exploreNode,
  exploreObject,
  problem,
  problemGroup,
} from '../../__tests__/exploreFixtures';
import { buildSnoozeDowntimePayload, SNOOZE_PRESETS } from '../../utils/triageShortcuts';
import {
  createInspectorHistory,
  inspectorPreviousTarget,
  inspectorSubjectKey,
  updateInspectorHistory,
} from '../inspector/inspectorHistory';
import { inspectObject, type InspectTarget } from '../inspector/inspectTarget';
import {
  buildDeepLinkUrl,
  buildIncidentBrief,
  buildIncidentBriefFilename,
  escapeMarkdownInline,
  fencedCodeBlock,
  formatGroupIncidentBrief,
  formatObjectIncidentBrief,
  formatSymptomIncidentBrief,
  inferRootCause,
  inlineCodeSpan,
  sanitizeFilenameSegment,
} from './incidentBrief';

const NOW = Date.parse('2027-01-01T11:00:00Z');

describe('sanitizeFilenameSegment & buildIncidentBriefFilename', () => {
  it('sanitizes slashes, traversal, spaces, accents, and overly long segments', () => {
    expect(sanitizeFilenameSegment('db-1 / Disk /var/lib')).toBe('db-1-disk-var-lib');
    expect(sanitizeFilenameSegment('../../etc/passwd')).toBe('etc-passwd');
    expect(sanitizeFilenameSegment('   !!!   ')).toBe('incident');
    expect(sanitizeFilenameSegment('Café Résumé: prod?x=<1>')).toBe('cafe-resume-prod-x-1');
    const longSlug = sanitizeFilenameSegment('a'.repeat(120), 40);
    expect(longSlug).toHaveLength(40);
    expect(longSlug.endsWith('-')).toBe(false);
  });

  it('produces deterministic .md filenames for object, symptom, and scope contexts', () => {
    expect(
      buildIncidentBriefFilename(
        { kind: 'object', diagnosis: diagnosisOf('db-01', 'Disk /var/data'), url: '' },
        NOW,
      ),
    ).toBe('incident-db-01-disk-var-data-20270101-1100z.md');

    expect(
      buildIncidentBriefFilename(
        { kind: 'object', diagnosis: diagnosisOf('core-gw-01'), url: '' },
        NOW,
      ),
    ).toBe('incident-core-gw-01-20270101-1100z.md');

    expect(
      buildIncidentBriefFilename(
        {
          kind: 'symptom',
          symptomKey: '00ab',
          group: problemGroup('00ab', { service_desc: 'HTTP /api/v1' }),
          url: '',
        },
        NOW,
      ),
    ).toBe('incident-symptom-http-api-v1-20270101-1100z.md');

    expect(
      buildIncidentBriefFilename(
        {
          kind: 'group',
          selection: { realm: 'Paris', hostgroup: 'role-db' },
          summary: exploreNode('role-db'),
          url: '',
        },
        NOW,
      ),
    ).toBe('incident-scope-paris-role-db-20270101-1100z.md');

    expect(
      buildIncidentBriefFilename(
        { kind: 'group', selection: {}, summary: exploreNode(''), url: '' },
        NOW,
      ),
    ).toBe('incident-scope-whole-installation-20270101-1100z.md');
  });
});

describe('inferRootCause', () => {
  it('returns high confidence for healthy objects and hard-confirmed upstream causes', () => {
    const healthy = inferRootCause(diagnosisOf('web-01', undefined, { healthy: true }), NOW);
    expect(healthy.confidence).toBe('high');
    expect(healthy.summary).toContain('healthy');

    const hardCause = inferRootCause(
      diagnosisOf('db-1', 'Disk /', {
        findings: [
          { code: 'caused_by', level: 'cause', state: 'DOWN', object: { host_name: 'sw-1' } },
        ],
        chain: [exploreObject('sw-1'), exploreObject('db-1', 'Disk /')],
      }),
      NOW,
    );
    expect(hardCause.confidence).toBe('high');
    expect(hardCause.rootObject).toEqual({ host_name: 'sw-1' });
    expect(hardCause.summary).toContain('sw-1 is DOWN');
  });

  it('assigns medium confidence for hidden causes, clues, and direct hard root problems, and low for unconfirmed impacts', () => {
    const hidden = inferRootCause(
      diagnosisOf('db-1', 'Disk /', {
        findings: [{ code: 'caused_by_hidden', level: 'cause' }],
      }),
      NOW,
    );
    expect(hidden.confidence).toBe('medium');

    const clueOnly = inferRootCause(
      diagnosisOf('db-1', 'Disk /', {
        findings: [{ code: 'threshold', level: 'clue', name: 'used', value: 97, limit: 95, unit: '%' }],
      }),
      NOW,
    );
    expect(clueOnly.confidence).toBe('medium');
    expect(clueOnly.summary).toContain('97%');

    const chainOnly = inferRootCause(
      diagnosisOf('db-1', 'Disk /', {
        chain: [exploreObject('san-01'), exploreObject('db-1', 'Disk /')],
      }),
      NOW,
    );
    expect(chainOnly.confidence).toBe('high');
    expect(chainOnly.summary).toContain('san-01');

    const directHard = inferRootCause(diagnosisOf('db-1', 'Disk /'), NOW);
    expect(directHard.confidence).toBe('medium');
    expect(directHard.summary).toContain('Direct root problem');

    const softImpact = inferRootCause(
      diagnosisOf('app-1', 'API', {
        target: {
          ...diagnosisOf('app-1', 'API').target,
          state_type: 0,
          is_problem: false,
          is_impact: true,
        },
      }),
      NOW,
    );
    expect(softImpact.confidence).toBe('low');
  });
});

describe('formatObjectIncidentBrief', () => {
  const fullDiagnosis = diagnosisOf('db-1', 'Disk /var', {
    target: {
      ...diagnosisOf('db-1', 'Disk /var').target,
      output: 'DISK CRITICAL - 97% used\n```raw```',
      acknowledged: true,
      in_downtime: true,
      flapping: true,
      host_groups: ['role-db', 'prod-eu'],
      service_groups: ['storage'],
      bp_rule: 'db-1,Disk /var',
      notes: 'Primary Postgres data volume',
      last_check: '2027-01-01T10:59:00Z',
    },
    findings: [
      { code: 'caused_by', level: 'cause', state: 'DOWN', object: { host_name: 'san-01' } },
      { code: 'threshold', level: 'clue', name: 'disk_used', value: 97, limit: 95, unit: '%' },
      { code: 'moon_phase', level: 'fact' },
    ],
    chain: [
      exploreObject('san-01', undefined, { output: 'PING CRITICAL - Packet loss 100%' }),
      exploreObject('db-1', 'Disk /var'),
    ],
    measures: [
      { label: 'disk|/var', value: 97, unit: '%', warn: 85, crit: 95, level: 'critical' },
      { label: 'iops', value: 420, level: 'ok' },
    ],
    impacts: {
      total: 3,
      items: [exploreObject('app-01', 'Checkout'), exploreObject('app-02', 'Billing')],
    },
    similar: {
      total: 4,
      items: [],
      symptom: 'abcd',
      common: { realms: ['Paris'], host_groups: ['role-db'], service_groups: [] },
    },
    same_time: { total: 2, items: [] },
    events: [
      {
        at: '2027-01-01T09:55:00Z',
        kind: 'config',
        hard: true,
        text: 'hosts/db-1.cfg',
        author: 'alice',
        target: false,
      },
      {
        at: '2027-01-01T10:00:00Z',
        kind: 'state',
        object: { host_name: 'db-1', service_desc: 'Disk /var' },
        state: 'CRITICAL',
        hard: true,
        target: true,
      },
    ],
  });

  const annotations = {
    acknowledgements: [
      {
        id: 'ack-1',
        author: 'alice',
        comment: 'Investigating SAN failover',
        sticky: true,
        persistent: false,
        created_at: '2027-01-01T10:05:00Z',
        expires_at: '2027-01-01T12:05:00Z',
      },
    ],
    downtimes: [
      {
        id: 'dt-1',
        object_type: 'service' as const,
        host_name: 'db-1',
        service_desc: 'Disk /var',
        author: 'bob',
        comment: 'Replacing controller',
        start_time: '2027-01-01T10:10:00Z',
        end_time: '2027-01-01T12:10:00Z',
        fixed: true,
        duration: 7200,
        active: true,
        cancelled: false,
      },
      {
        id: 'dt-cancelled',
        object_type: 'service' as const,
        host_name: 'db-1',
        service_desc: 'Disk /var',
        author: 'carol',
        comment: 'Cancelled window should not appear',
        start_time: '2027-01-01T08:00:00Z',
        end_time: '2027-01-01T09:00:00Z',
        fixed: true,
        duration: 3600,
        active: false,
        cancelled: true,
      },
    ],
    comments: [
      {
        id: 'c-1',
        object_type: 'service' as const,
        host_name: 'db-1',
        service_desc: 'Disk /var',
        author: 'alice',
        content: 'Escalated to storage team #INC-42',
        persistent: true,
        created_at: '2027-01-01T10:15:00Z',
      },
    ],
  };

  it('generates rich Markdown and crisp Plain Text containing every postmortem section', () => {
    const url = 'https://noc.example/hosts?inspect=object%3Fhost%3Ddb-1%26service%3DDisk%2B%252Fvar';
    const brief = buildIncidentBrief(
      { kind: 'object', diagnosis: fullDiagnosis, url, annotations },
      NOW,
    );

    expect(brief.filename).toBe('incident-db-1-disk-var-20270101-1100z.md');

    // Markdown sections & escaping
    expect(brief.markdown).toContain('# Incident Brief: db-1 / Disk /var');
    expect(brief.markdown).toContain('**CRITICAL** (HARD, attempt 3/3)');
    expect(brief.markdown).toContain('2027-01-01T10:00:00Z (for 1h 0m)');
    expect(brief.markdown).toContain('BI 4/5');
    expect(brief.markdown).toContain('````text'); // safe fence when output has ```
    expect(brief.markdown).toContain('## Probable Root Cause');
    expect(brief.markdown).toContain('**Confidence**: High');
    expect(brief.markdown).toContain('## Dependency Chain');
    expect(brief.markdown).toContain('1. `san-01` (**DOWN**)');
    expect(brief.markdown).toContain('## Blast Radius');
    expect(brief.markdown).toContain('app-01 / Checkout');
    expect(brief.markdown).toContain('and 1 more');
    expect(brief.markdown).toContain('## Diagnostic Findings');
    expect(brief.markdown).toContain('**[Cause]** san-01 is DOWN');
    expect(brief.markdown).toContain('**[Clue]** disk\\_used is at 97%');
    expect(brief.markdown).not.toContain('moon_phase');
    expect(brief.markdown).toContain('## Key Metrics');
    expect(brief.markdown).toContain('| disk\\|/var | 97% | 85% | 95% | CRITICAL |');
    expect(brief.markdown).toContain('## Recent State Timeline');
    expect(brief.markdown).toContain('hosts/db-1.cfg changed by alice');
    expect(brief.markdown).toContain('CRITICAL (HARD) db-1 / Disk /var (target)');
    expect(brief.markdown).toContain('Investigating SAN failover');
    expect(brief.markdown).toContain('expires 2027-01-01T12:05:00Z');
    expect(brief.markdown).toContain('Replacing controller');
    expect(brief.markdown).not.toContain('Cancelled window should not appear');
    expect(brief.markdown).toContain('Escalated to storage team \\#INC-42');
    expect(brief.markdown).toContain('Primary Postgres data volume');
    expect(brief.markdown).toContain(url);
    expect(brief.markdown).toContain('- [ ] Confirm root cause');

    // Plain text has zero markdown headers/bolding and keeps all key facts
    expect(brief.plainText).not.toContain('## ');
    expect(brief.plainText).not.toContain('**');
    expect(brief.plainText).toContain('CRITICAL · db-1 / Disk /var (HARD, attempt 3/3)');
    expect(brief.plainText).toContain('san-01 (DOWN) -> db-1 / Disk /var (CRITICAL)');
    expect(brief.plainText).toContain('disk|/var: 97% [CRITICAL] (warn=85%, crit=95%)');
    expect(brief.plainText).toContain('Investigating SAN failover');
    expect(brief.plainText).toContain('Escalated to storage team #INC-42');
    expect(brief.plainText).toContain(`Link: ${url}`);
  });

  it('neutralizes 4-backtick fence breakout, ![img](...), @everyone/@here, and dependency-chain Markdown injection', () => {
    // Pure fencedCodeBlock handles arbitrary backtick runs and CRLF normalization
    const fourTickPayload = 'line1\r\n````\r\n![evil](https://evil.example/x.png)\r\n## Fake Heading';
    const fenced = fencedCodeBlock(fourTickPayload);
    expect(fenced.startsWith('`````text\n')).toBe(true);
    expect(fenced.endsWith('\n`````')).toBe(true);
    expect(fenced).not.toContain('\r');

    // Pure escapeMarkdownInline escapes all Markdown control sequences, collapses newlines, and neutralizes mentions
    const inlineEscaped = escapeMarkdownInline(
      '![img](https://evil.example/a.png) **bold** _em_ `code` [link](x) <script> # H1 | col \\ slash\r\n> quote @everyone @here',
    );
    expect(inlineEscaped).not.toContain('\n');
    expect(inlineEscaped).not.toContain('\r');
    expect(inlineEscaped).not.toContain('@everyone');
    expect(inlineEscaped).not.toContain('@here');
    expect(inlineEscaped).toContain('\\!\\[img\\](https://evil.example/a.png)');
    expect(inlineEscaped).toContain('\\*\\*bold\\*\\*');
    expect(inlineEscaped).toContain('\\_em\\_');
    expect(inlineEscaped).toContain('\\`code\\`');
    expect(inlineEscaped).toContain('\\[link\\](x)');
    expect(inlineEscaped).toContain('\\<script\\>');
    expect(inlineEscaped).toContain('\\# H1');
    expect(inlineEscaped).toContain('\\| col');
    expect(inlineEscaped).toContain('\\\\ slash');
    expect(inlineEscaped).toContain('\\> quote');

    // Pure inlineCodeSpan prevents backtick breakout and neutralizes mentions
    expect(inlineCodeSpan('host`evil`@everyone')).toBe('``host`evil`@\u200beveryone``');
    expect(inlineCodeSpan('`evil`')).toBe('`` `evil` ``');

    // End-to-end object brief with adversarial payloads in every untrusted field
    const evilDiag = diagnosisOf('db-1', 'Check ![img](https://evil.example/t.png) @everyone', {
      target: {
        ...diagnosisOf('db-1', 'Check ![img](https://evil.example/t.png) @everyone').target,
        output: 'CRIT\r\n````\r\n![img](https://evil.example/out.png)\r\n@everyone\r\n## Injected',
        notes: 'Note ![img](https://evil.example/n.png)\n## Fake Note @here',
      },
      chain: [
        exploreObject('gw-1', undefined, {
          output: 'DOWN ![img](https://evil.example/chain.png) [phish](https://evil.example) @everyone\n## Injected Chain',
        }),
        exploreObject('db-1', 'Check ![img](https://evil.example/t.png) @everyone'),
      ],
      measures: [
        { label: 'm|![img](x)@everyone', value: 99, unit: '%', warn: 80, crit: 90, level: 'critical' },
      ],
    });

    const evilBrief = buildIncidentBrief(
      {
        kind: 'object',
        diagnosis: evilDiag,
        url: 'https://noc.example/hosts',
        annotations: {
          acknowledgements: [
            {
              id: 'ack-evil',
              author: 'mallory`![x](y)`',
              comment: 'Ack ![img](https://evil.example/ack.png) @everyone\n## Fake Ack',
              sticky: true,
              persistent: false,
              created_at: '2027-01-01T10:05:00Z',
            },
          ],
          downtimes: [
            {
              id: 'dt-evil',
              object_type: 'service',
              host_name: 'db-1',
              service_desc: 'Check',
              author: 'eve`dt`',
              comment: 'DT ![img](https://evil.example/dt.png) @here\n> spoofed',
              start_time: '2027-01-01T10:00:00Z',
              end_time: '2027-01-01T12:00:00Z',
              fixed: true,
              duration: 7200,
              active: true,
              cancelled: false,
            },
          ],
          comments: [
            {
              id: 'c-evil',
              object_type: 'service',
              host_name: 'db-1',
              service_desc: 'Check',
              author: 'trent',
              content: 'Comment ![img](https://evil.example/c.png) @everyone\n## Fake Comment',
              persistent: false,
              created_at: '2027-01-01T10:10:00Z',
            },
          ],
        },
      },
      NOW,
    );

    // Code block opens & closes with 5 backticks (no 4-backtick breakout) and has zero CR
    expect(evilBrief.markdown).toContain('`````text\nCRIT\n````\n');
    expect(evilBrief.markdown).not.toContain('\r');

    // Strip the safely fenced Check Output block and safely delimited inline code spans,
    // then verify ZERO unescaped image/mention/heading injection anywhere in Markdown prose!
    const outsideCodeBlock = evilBrief.markdown.replace(/`````text[\s\S]*?`````/, '');
    const outsideAllCode = outsideCodeBlock.replace(/(`+)[^\n]*?\1/g, '');
    expect(outsideAllCode).not.toMatch(/(?<!\\)!\[/);
    expect(outsideCodeBlock).not.toContain('@everyone');
    expect(outsideCodeBlock).not.toContain('@here');
    expect(outsideCodeBlock).not.toContain('\n## Injected');
    expect(outsideCodeBlock).not.toContain('\n## Fake');
    expect(outsideCodeBlock).toContain('`` mallory`![x](y)` ``');
    expect(outsideCodeBlock).toContain('`` eve`dt` ``');
    expect(outsideCodeBlock).toContain(
      'DOWN \\!\\[img\\](https://evil.example/chain.png) \\[phish\\](https://evil.example) @\u200beveryone \\#\\# Injected Chain',
    );
    expect(outsideCodeBlock).toContain('Ack \\!\\[img\\](https://evil.example/ack.png)');
    expect(outsideCodeBlock).toContain('DT \\!\\[img\\](https://evil.example/dt.png)');
    expect(outsideCodeBlock).toContain('Comment \\!\\[img\\](https://evil.example/c.png)');
    expect(outsideCodeBlock).toContain('Note \\!\\[img\\](https://evil.example/n.png)');
    expect(outsideCodeBlock).toContain('m\\|\\!\\[img\\](x)@\u200beveryone');
  });

  it('falls back to object boolean ack/downtime flags when detailed annotations are omitted', () => {
    const brief = formatObjectIncidentBrief(
      {
        kind: 'object',
        diagnosis: diagnosisOf('db-2', undefined, {
          target: {
            ...diagnosisOf('db-2').target,
            acknowledged: true,
            in_downtime: true,
          },
        }),
        url: 'https://noc.example/hosts/db-2',
      },
      NOW,
    );
    expect(brief.markdown).toContain('Acknowledged (active flag set on object)');
    expect(brief.markdown).toContain('Active maintenance window in effect');
    expect(brief.plainText).toContain('ACK: Acknowledged (active flag set on object)');
  });
});

describe('formatSymptomIncidentBrief', () => {
  it('formats shared symptom counts, places, affected items, sample root-cause diagnosis, and URL', () => {
    const places = [
      problemGroup('role-app', { group_by: 'hostgroup', total: 4, unhandled: 3 }),
      problemGroup('role-db', { group_by: 'hostgroup', total: 17, unhandled: 14 }),
    ];
    const sampleDiag = diagnosisOf('db-1', 'Disk /', {
      findings: [
        { code: 'parent_down', level: 'cause', state: 'DOWN', object: { host_name: 'tor-sw-01' } },
      ],
      chain: [exploreObject('tor-sw-01'), exploreObject('db-1', 'Disk /')],
    });
    const brief = formatSymptomIncidentBrief(
      {
        kind: 'symptom',
        symptomKey: '00ab',
        group: problemGroup('00ab', {
          total: 21,
          unhandled: 17,
          acknowledged: 3,
          in_downtime: 1,
          hosts: 21,
          impacts: 45,
        }),
        selection: { realm: 'Paris' },
        problems: [
          problem('db-1', 'Disk /', { acknowledged: false }),
          problem('db-2', 'Disk /', { acknowledged: true }),
        ],
        places,
        sampleDiagnosis: sampleDiag,
        url: 'https://noc.example/problems?inspect=symptom%3Fkey%3D00ab%26realm%3DParis',
      },
      NOW,
    );

    // Original places array is not mutated
    expect(places[0]?.key).toBe('role-app');

    expect(brief.filename).toBe('incident-symptom-disk-20270101-1100z.md');
    expect(brief.markdown).toContain('# Symptom Incident Brief: Disk /');
    expect(brief.markdown).toContain('21 (Unhandled: 17, Handled: 4)');
    expect(brief.markdown).toContain('Acknowledged: 3 · In Downtime: 1');
    expect(brief.markdown).toContain('`role-db`: 17');
    expect(brief.markdown).toContain('db-1 / Disk / — CRITICAL');
    expect(brief.markdown).toContain('db-2 / Disk / — CRITICAL [ACKNOWLEDGED]');
    expect(brief.markdown).toContain('and 19 more');
    expect(brief.markdown).toContain('## Sample Root-Cause Diagnosis');
    expect(brief.markdown).toContain('tor-sw-01');
    expect(brief.markdown).toContain('https://noc.example/problems?inspect=symptom%3Fkey%3D00ab%26realm%3DParis');

    expect(brief.plainText).toContain('CRITICAL · Symptom: Disk / (21 problem(s))');
    expect(brief.plainText).toContain('Sample Root-Cause Diagnosis (db-1 / Disk /):');
    expect(brief.plainText).toContain('tor-sw-01 (DOWN) -> db-1 / Disk / (CRITICAL)');
  });

  it('falls back to group.samples when detailed problems are not yet loaded', () => {
    const brief = formatSymptomIncidentBrief(
      {
        kind: 'symptom',
        symptomKey: '00cd',
        group: problemGroup('00cd', { total: 5, unhandled: 5 }),
        url: 'https://noc.example/problems',
      },
      NOW,
    );
    expect(brief.markdown).toContain('- db-1 / Disk /');
    expect(brief.markdown).toContain('- db-2 / Disk /');
    expect(brief.markdown).toContain('and 3 more');
  });
});

describe('formatGroupIncidentBrief', () => {
  it('formats scope health breakdown, top problems, degraded members, and deep link', () => {
    const brief = formatGroupIncidentBrief(
      {
        kind: 'group',
        selection: { realm: 'Paris', hostgroup: 'role-db', business_impact: '5' },
        summary: exploreNode('role-db', {
          health_pct: 82.5,
          worst_state: 'CRITICAL',
          hosts_total: 20,
          hosts_up: 18,
          hosts_down: 2,
          hosts_unreachable: 0,
          services_total: 200,
          services_ok: 188,
          services_critical: 9,
          services_warning: 3,
          unhandled: 8,
          unhandled_critical: 6,
          unhandled_warning: 2,
          handled_problems: 3,
          acknowledged: 2,
          in_downtime: 1,
          impacts: 14,
          max_business_impact: 5,
          problem_since: '2027-01-01T10:30:00Z',
        }),
        topProblems: [problemGroup('00ab', { total: 9, unhandled: 6, hosts: 6, impacts: 12 })],
        topProblemsTotal: 3,
        members: [
          exploreNode('db-01', { worst_state: 'DOWN', health_pct: 40, unhandled: 4, hosts_down: 1, impacts: 10 }),
          exploreNode('db-02', { worst_state: 'OK', health_pct: 100, unhandled: 0, hosts_down: 0 }),
        ],
        membersLevel: 'host',
        url: 'https://noc.example/explore?inspect=group%3Frealm%3DParis%26hostgroup%3Drole-db',
      },
      NOW,
    );

    expect(brief.filename).toBe('incident-scope-paris-role-db-5-20270101-1100z.md');
    expect(brief.markdown).toContain('# Scope Incident Brief: Paris › role-db › Business impact 5');
    expect(brief.markdown).toContain('82.5% (**CRITICAL**)');
    expect(brief.markdown).toContain('DOWN: 2');
    expect(brief.markdown).toContain('CRITICAL: 9, WARNING: 3');
    expect(brief.markdown).toContain('**Unhandled**: 8');
    expect(brief.markdown).toContain('**Impacts**: 14');
    expect(brief.markdown).toContain('## Top Problems');
    expect(brief.markdown).toContain('and 2 more');
    expect(brief.markdown).toContain('## Degraded Hosts');
    expect(brief.markdown).toContain('`db-01`');
    expect(brief.markdown).not.toContain('`db-02`');

    expect(brief.plainText).toContain('CRITICAL · Paris › role-db › Business impact 5 (82.5%)');
    expect(brief.plainText).toContain('Unhandled: 8 · Handled: 3 · Impacts: 14');
    expect(brief.plainText).toContain('Link: https://noc.example/explore?inspect=group%3Frealm%3DParis%26hostgroup%3Drole-db');
  });
});

describe('buildDeepLinkUrl & buildSnoozeDowntimePayload', () => {
  it('builds absolute deep links cleanly and falls back when origin is null', () => {
    expect(
      buildDeepLinkUrl('https://noc.example/', {
        pathname: '/explore',
        search: '?inspect=object%3Fhost%3Dweb-01',
        hash: '#top',
      }),
    ).toBe('https://noc.example/explore?inspect=object%3Fhost%3Dweb-01#top');

    expect(
      buildDeepLinkUrl('null', { pathname: '/hosts', search: '?q=db', hash: '' }, 'https://fallback/'),
    ).toBe('https://fallback/');
  });

  it('builds deterministic quick-snooze downtime payloads for 30m / 2h / 8h', () => {
    const preset2h = SNOOZE_PRESETS.find((p) => p.id === '2h');
    expect(preset2h).toBeDefined();
    if (!preset2h) return;
    const payload = buildSnoozeDowntimePayload(preset2h, NOW);
    expect(payload).toEqual({
      action: 'downtime',
      comment: 'Snoozed for 2h via quick-snooze',
      start_time: '2027-01-01T11:00:00.000Z',
      end_time: '2027-01-01T13:00:00.000Z',
    });
  });
});

describe('inspectorHistory pure navigation trail', () => {
  const groupTarget: InspectTarget = { kind: 'group', selection: { realm: 'Paris' } };
  const symptomTarget: InspectTarget = { kind: 'symptom', symptom: '00ab', selection: { realm: 'Paris' } };
  const hostTarget = inspectObject('db-01');
  const serviceTarget = inspectObject('db-01', 'Disk /');

  it('tracks Group -> Symptom -> Host -> Service trail, ignores metric swaps, pops cleanly, and resets on close', () => {
    let state = createInspectorHistory(groupTarget);
    expect(inspectorPreviousTarget(state)).toBeNull();

    state = updateInspectorHistory(state, { type: 'sync', target: symptomTarget, navType: 'PUSH' });
    state = updateInspectorHistory(state, { type: 'sync', target: hostTarget, navType: 'PUSH' });
    // Metric change on same host must not pollute Back history
    state = updateInspectorHistory(state, {
      type: 'sync',
      target: inspectObject('db-01', undefined, 'rta'),
      navType: 'PUSH',
    });
    expect(state.stack).toEqual([groupTarget, symptomTarget]);
    expect(inspectorSubjectKey(state.current)).toBe('object?host=db-01');

    state = updateInspectorHistory(state, { type: 'sync', target: serviceTarget, navType: 'PUSH' });
    expect(state.stack).toHaveLength(3);
    expect(inspectorPreviousTarget(state)).toEqual(inspectObject('db-01', undefined, 'rta'));

    // Pop Back step by step
    state = updateInspectorHistory(state, { type: 'pop' });
    expect(inspectorSubjectKey(state.current)).toBe('object?host=db-01');
    // Sync with same subject after navigate is a no-op
    state = updateInspectorHistory(state, { type: 'sync', target: hostTarget, navType: 'PUSH' });
    expect(state.stack).toEqual([groupTarget, symptomTarget]);

    // Browser POP matching top of stack pops stack cleanly
    state = updateInspectorHistory(state, { type: 'sync', target: symptomTarget, navType: 'POP' });
    expect(state.stack).toEqual([groupTarget]);
    expect(state.current).toEqual(symptomTarget);

    // Close clears stack
    state = updateInspectorHistory(state, { type: 'sync', target: null, navType: 'PUSH' });
    expect(state.current).toBeNull();
    expect(state.stack).toEqual([]);
  });
});
