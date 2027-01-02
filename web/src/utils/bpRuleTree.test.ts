// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import {
  bpLeafKey,
  evaluateBPRuleTree,
  insertAtCursor,
  matchSimpleGlob,
  nextWhatIfOverride,
  parseBPRule,
  type BPRuleDependencyInput,
  type BPRuleResolvedRefs,
} from './bpRuleTree';

describe('parseBPRule & evaluateBPRuleTree', () => {
  it('parses and evaluates AND, OR, NOT, and parenthesized groups with Go severity parity', () => {
    const parsed = parseBPRule(
      '(web-01,HTTP | web-02,HTTP) & db-primary,PostgreSQL & !backup-01,Maintenance',
    );
    expect(parsed.ok).toBe(true);
    if (!parsed.ok) return;

    const deps: BPRuleDependencyInput[] = [
      { host_name: 'web-01', service_desc: 'HTTP', state: 'CRITICAL' },
      { host_name: 'web-02', service_desc: 'HTTP', state: 'OK' },
      { host_name: 'db-primary', service_desc: 'PostgreSQL', state: 'OK' },
      { host_name: 'backup-01', service_desc: 'Maintenance', state: 'CRITICAL' },
    ];

    const live = evaluateBPRuleTree(parsed.root, deps);
    expect(live.kind).toBe('and');
    expect(live.state).toBe('OK');
    expect(live.liveState).toBe('OK');
    expect(live.simulated).toBe(false);
    if (live.kind === 'and') {
      expect(live.okCount).toBe(3);
      expect(live.totalCount).toBe(3);
    }

    // What-If: simulate web-02,HTTP -> CRITICAL (breaks the OR failover cluster!)
    const sim = evaluateBPRuleTree(parsed.root, deps, {
      [bpLeafKey('web-02', 'HTTP')]: 'CRITICAL',
    });
    expect(sim.liveState).toBe('OK');
    expect(sim.state).toBe('CRITICAL');
    expect(sim.simulated).toBe(true);

    // NOT keeps WARNING unchanged (Shinken / Go parity)
    const simWarn = evaluateBPRuleTree(parsed.root, deps, {
      [bpLeafKey('backup-01', 'Maintenance')]: 'WARNING',
    });
    expect(simWarn.state).toBe('WARNING');
  });

  it('respects Go severity ordering OK < UNKNOWN < WARNING < CRITICAL in AND / OR gates', () => {
    const andParsed = parseBPRule('h1,s1 & h2,s2');
    const orParsed = parseBPRule('h1,s1 | h2,s2');
    expect(andParsed.ok && orParsed.ok).toBe(true);
    if (!andParsed.ok || !orParsed.ok) return;

    const deps: BPRuleDependencyInput[] = [
      { host_name: 'h1', service_desc: 's1', state: 'WARNING' },
      { host_name: 'h2', service_desc: 's2', state: 'UNKNOWN' },
    ];
    // WARNING (3) is more severe than UNKNOWN (2)
    expect(evaluateBPRuleTree(andParsed.root, deps).state).toBe('WARNING');
    expect(evaluateBPRuleTree(orParsed.root, deps).state).toBe('UNKNOWN');
  });

  it('parses and evaluates list thresholds (N of:), percentage thresholds (N% of:), negative (-N of:), and triple (A,B,C of:)', () => {
    const deps: BPRuleDependencyInput[] = [
      { host_name: 'web-1', service_desc: 'HTTP', state: 'OK' },
      { host_name: 'web-2', service_desc: 'HTTP', state: 'OK' },
      { host_name: 'web-3', service_desc: 'HTTP', state: 'CRITICAL' },
    ];

    // List form: 2 of: 3 OK -> OK, then simulate web-2 -> WARNING -> degrades to WARNING
    const listRule = parseBPRule('2 of: web-1,HTTP, web-2,HTTP, web-3,HTTP');
    expect(listRule.ok).toBe(true);
    if (!listRule.ok) return;
    const listLive = evaluateBPRuleTree(listRule.root, deps);
    expect(listLive.state).toBe('OK');
    if (listLive.kind === 'threshold') {
      expect(listLive.okCount).toBe(2);
      expect(listLive.totalCount).toBe(3);
      expect(listLive.gateLabel).toBe('2 of:');
    }
    const listWarn = evaluateBPRuleTree(listRule.root, deps, {
      'web-2,HTTP': 'WARNING',
    });
    expect(listWarn.state).toBe('WARNING');
    const listCrit = evaluateBPRuleTree(listRule.root, deps, {
      'web-2,HTTP': 'CRITICAL',
    });
    expect(listCrit.state).toBe('CRITICAL');

    // Percentage threshold: 50% of:
    const pctRule = parseBPRule('50% of: web-1,HTTP & web-2,HTTP & web-3,HTTP');
    expect(pctRule.ok).toBe(true);
    if (!pctRule.ok) return;
    expect(evaluateBPRuleTree(pctRule.root, deps).state).toBe('OK');
    expect(
      evaluateBPRuleTree(pctRule.root, deps, { 'web-2,HTTP': 'CRITICAL' }).state,
    ).toBe('CRITICAL');

    // Negative threshold: -1 of: (all but 1 = 2 of 3)
    const negRule = parseBPRule('-1 of: web-1,HTTP, web-2,HTTP, web-3,HTTP');
    expect(negRule.ok).toBe(true);
    if (!negRule.ok) return;
    expect(evaluateBPRuleTree(negRule.root, deps).state).toBe('OK');
    expect(
      evaluateBPRuleTree(negRule.root, deps, { 'web-1,HTTP': 'CRITICAL' }).state,
    ).toBe('CRITICAL');

    // Triple threshold: A,B,C of:
    const tripleRule = parseBPRule('2,1,2 of: web-1,HTTP & web-2,HTTP & web-3,HTTP');
    expect(tripleRule.ok).toBe(true);
    if (!tripleRule.ok) return;
    // 1 crit triggers warn threshold (1 warn+crit >= 1) -> WARNING
    expect(evaluateBPRuleTree(tripleRule.root, deps).state).toBe('WARNING');
    // 2 crits trigger critical threshold (>= 2) -> CRITICAL
    expect(
      evaluateBPRuleTree(tripleRule.root, deps, { 'web-2,HTTP': 'CRITICAL' }).state,
    ).toBe('CRITICAL');
  });

  it('expands wildcard refs against live preview dependencies inside thresholds', () => {
    const parsed = parseBPRule('2 of: web-*,HTTP');
    expect(parsed.ok).toBe(true);
    if (!parsed.ok) return;
    const deps: BPRuleDependencyInput[] = [
      { host_name: 'web-01', service_desc: 'HTTP', state: 'OK' },
      { host_name: 'web-02', service_desc: 'HTTP', state: 'OK' },
      { host_name: 'web-03', service_desc: 'HTTP', state: 'CRITICAL' },
    ];
    const tree = evaluateBPRuleTree(parsed.root, deps);
    expect(tree.kind).toBe('threshold');
    if (tree.kind === 'threshold') {
      expect(tree.children).toHaveLength(3);
      expect(tree.okCount).toBe(2);
      expect(tree.state).toBe('OK');
    }
  });

  it('reports parse errors cleanly for malformed expressions', () => {
    expect(parseBPRule('').ok).toBe(false);
    expect(parseBPRule('(a,b & c,d').ok).toBe(false);
    expect(parseBPRule('5 of: a,b, c,d').ok).toBe(false);
    expect(parseBPRule('a,b )').ok).toBe(false);
  });

  it('cycles What-If override LIVE -> CRITICAL -> WARNING -> OK -> LIVE', () => {
    expect(nextWhatIfOverride(undefined)).toBe('CRITICAL');
    expect(nextWhatIfOverride('CRITICAL')).toBe('WARNING');
    expect(nextWhatIfOverride('WARNING')).toBe('OK');
    expect(nextWhatIfOverride('OK')).toBeUndefined();
  });

  it('expands g:, h:, l:, t: selectors and glob leaves accurately using server resolvedRefs (H7-ui)', () => {
    const parsed = parseBPRule('g:web-tier,HTTP & g:db-tier,PostgreSQL & l:env=prod,Health & t:edge-tpl & h:cache-nodes');
    expect(parsed.ok).toBe(true);
    if (!parsed.ok) return;

    const deps: BPRuleDependencyInput[] = [
      { host_name: 'web-01', service_desc: 'HTTP', state: 'OK' },
      { host_name: 'web-02', service_desc: 'HTTP', state: 'OK' },
      { host_name: 'db-01', service_desc: 'PostgreSQL', state: 'CRITICAL' },
      { host_name: 'api-01', service_desc: 'Health', state: 'OK' },
      { host_name: 'edge-01', service_desc: '', state: 'UP' },
      { host_name: 'cache-01', service_desc: '', state: 'UP' },
      { host_name: 'cache-02', service_desc: '', state: 'UP' },
    ];
    const resolvedRefs: BPRuleResolvedRefs = {
      'g:web-tier,HTTP': [
        { host_name: 'web-01', service_desc: 'HTTP', state: 'OK' },
        { host_name: 'web-02', service_desc: 'HTTP', state: 'OK' },
      ],
      'g:db-tier,PostgreSQL': [
        { host_name: 'db-01', service_desc: 'PostgreSQL', state: 'CRITICAL' },
      ],
      'l:env=prod,Health': [
        { host_name: 'api-01', service_desc: 'Health', state: 'OK' },
      ],
      't:edge-tpl': [
        { host_name: 'edge-01', service_desc: '', state: 'UP' },
      ],
      'h:cache-nodes': [
        { host_name: 'cache-01', service_desc: '', state: 'UP' },
        { host_name: 'cache-02', service_desc: '', state: 'UP' },
      ],
    };

    const tree = evaluateBPRuleTree(parsed.root, deps, {}, '', resolvedRefs);
    expect(tree.kind).toBe('and');
    if (tree.kind !== 'and') return;

    // g:web-tier,HTTP expands strictly to web-01 & web-02 (NOT db-01 or api-01)
    const webBranch = tree.children[0];
    expect(webBranch?.kind).toBe('and');
    if (webBranch?.kind === 'and') {
      expect(webBranch.children.map((c) => (c.kind === 'leaf' ? c.leafKey : c.id))).toEqual([
        'web-01,HTTP',
        'web-02,HTTP',
      ]);
      expect(webBranch.state).toBe('OK');
    }

    // g:db-tier,PostgreSQL resolves strictly to db-01 / PostgreSQL (CRITICAL)
    const dbBranch = tree.children[1];
    expect(dbBranch?.kind).toBe('leaf');
    if (dbBranch?.kind === 'leaf') {
      expect(dbBranch.leafKey).toBe('db-01,PostgreSQL');
      expect(dbBranch.state).toBe('CRITICAL');
    }

    // h:cache-nodes expands to both cache hosts with serviceDesc undefined (host leaves)
    const cacheBranch = tree.children[4];
    expect(cacheBranch?.kind).toBe('and');
    if (cacheBranch?.kind === 'and') {
      expect(cacheBranch.children.map((c) => (c.kind === 'leaf' ? c.leafKey : c.id))).toEqual([
        'cache-01',
        'cache-02',
      ]);
      expect(cacheBranch.children[0]?.kind === 'leaf' && cacheBranch.children[0].serviceDesc).toBeUndefined();
    }

    // Empty server resolution for an unmatched group must stay unmatched instead of grabbing unrelated deps
    const emptyParsed = parseBPRule('g:empty-group,HTTP');
    expect(emptyParsed.ok).toBe(true);
    if (!emptyParsed.ok) return;
    const emptyTree = evaluateBPRuleTree(emptyParsed.root, deps, {}, '', {
      'g:empty-group,HTTP': [],
    });
    expect(emptyTree.kind).toBe('leaf');
    if (emptyTree.kind === 'leaf') {
      expect(emptyTree.matchedLive).toBe(false);
      expect(emptyTree.isConcrete).toBe(false);
    }
  });

  it('supports [...] character classes, negation, ranges, and backslash escapes in matchSimpleGlob', () => {
    expect(matchSimpleGlob('web-[1-3]', 'web-2')).toBe(true);
    expect(matchSimpleGlob('web-[1-3]', 'web-4')).toBe(false);
    expect(matchSimpleGlob('web-[!1-3]', 'web-4')).toBe(true);
    expect(matchSimpleGlob('web-[^1-3]', 'web-2')).toBe(false);
    expect(matchSimpleGlob('node-[ac]', 'node-c')).toBe(true);
    expect(matchSimpleGlob('node-[]a]', 'node-]')).toBe(true);
    expect(matchSimpleGlob('host\\[1\\]', 'host[1]')).toBe(true);
    expect(matchSimpleGlob('host\\*1', 'host*1')).toBe(true);
    expect(matchSimpleGlob('host\\*1', 'hostX1')).toBe(false);
    expect(matchSimpleGlob('host\\?1', 'host?1')).toBe(true);
    expect(matchSimpleGlob('host\\?1', 'hostA1')).toBe(false);
    expect(matchSimpleGlob('a[\\]-]b', 'a]b')).toBe(true);
    // Unclosed '[' and reversed range '[z-a]' fall back to literal '['
    expect(matchSimpleGlob('svc-[unclosed', 'svc-[unclosed')).toBe(true);
    expect(matchSimpleGlob('svc-[z-a]', 'svc-[z-a]')).toBe(true);

    // Fallback expansion without resolvedRefs uses the upgraded glob matcher
    const parsed = parseBPRule('2 of: web-[1-3],HTTP');
    expect(parsed.ok).toBe(true);
    if (!parsed.ok) return;
    const deps: BPRuleDependencyInput[] = [
      { host_name: 'web-1', service_desc: 'HTTP', state: 'OK' },
      { host_name: 'web-2', service_desc: 'HTTP', state: 'OK' },
      { host_name: 'web-4', service_desc: 'HTTP', state: 'CRITICAL' },
    ];
    const evaluated = evaluateBPRuleTree(parsed.root, deps);
    expect(evaluated.kind).toBe('threshold');
    if (evaluated.kind === 'threshold') {
      expect(evaluated.children).toHaveLength(2);
      expect(evaluated.state).toBe('OK');
    }
  });

  it('inserts host,service refs cleanly at the cursor position', () => {
    expect(insertAtCursor('', 'web-01,HTTP', 0, 0)).toEqual({
      next: 'web-01,HTTP',
      cursor: 11,
    });
    expect(insertAtCursor('( | db-1,PG)', 'web-01,HTTP', 1, 1)).toEqual({
      next: '(web-01,HTTP | db-1,PG)',
      cursor: 12,
    });
    expect(insertAtCursor('web-01,HTTP &', 'web-02,HTTP', 13, 13)).toEqual({
      next: 'web-01,HTTP & web-02,HTTP',
      cursor: 25,
    });
    expect(insertAtCursor('a,b & old,svc & c,d', 'new,svc', 6, 13)).toEqual({
      next: 'a,b & new,svc & c,d',
      cursor: 13,
    });
  });
});
