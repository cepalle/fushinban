// SPDX-License-Identifier: AGPL-3.0-or-later

import { assertNever } from './assertNever';

export type BPServiceState = 'OK' | 'WARNING' | 'CRITICAL' | 'UNKNOWN';
export type BPOverrideState = 'CRITICAL' | 'WARNING' | 'OK';

export interface BPRuleCount {
  readonly n: number;
  readonly percent: boolean;
}

export type BPRuleAstNode =
  | {
      readonly kind: 'ref';
      readonly hostPattern: string;
      readonly servicePattern: string;
      readonly raw: string;
    }
  | {
      readonly kind: 'not';
      readonly child: BPRuleAstNode;
    }
  | {
      readonly kind: 'and';
      readonly children: readonly BPRuleAstNode[];
    }
  | {
      readonly kind: 'or';
      readonly children: readonly BPRuleAstNode[];
    }
  | {
      readonly kind: 'threshold';
      readonly ok: BPRuleCount;
      readonly warning?: BPRuleCount;
      readonly critical?: BPRuleCount;
      readonly triple: boolean;
      readonly list: boolean;
      readonly header: string;
      readonly children: readonly BPRuleAstNode[];
    };

export type ParseBPRuleResult =
  | { readonly ok: true; readonly root: BPRuleAstNode }
  | { readonly ok: false; readonly error: string; readonly position: number };

export interface BPRuleDependencyInput {
  readonly host_name: string;
  readonly service_desc?: string;
  readonly state: string;
}

/** Server-resolved members keyed by raw selector/glob/ref string from `preview.resolved_refs`. */
export type BPRuleResolvedRefs = Readonly<Record<string, readonly BPRuleDependencyInput[]>>;

export interface EvaluatedBPLeafNode {
  readonly kind: 'leaf';
  readonly id: string;
  readonly label: string;
  readonly leafKey: string;
  readonly hostName: string;
  readonly serviceDesc?: string;
  readonly isConcrete: boolean;
  readonly matchedLive: boolean;
  readonly liveState: BPServiceState;
  readonly state: BPServiceState;
  readonly override?: BPOverrideState;
  readonly simulated: boolean;
}

export interface EvaluatedBPGateNode {
  readonly kind: 'and' | 'or' | 'not' | 'threshold';
  readonly id: string;
  readonly gateLabel: string;
  readonly requiredLabel?: string;
  readonly okCount: number;
  readonly totalCount: number;
  readonly liveState: BPServiceState;
  readonly state: BPServiceState;
  readonly simulated: boolean;
  readonly children: readonly EvaluatedBPNode[];
}

export type EvaluatedBPNode = EvaluatedBPLeafNode | EvaluatedBPGateNode;

const MAX_PARSE_DEPTH = 64;
const MAX_THRESHOLD_CHILDREN = 4096;
const HOST_SELECTOR_FLAGS = 'grlth';
const SERVICE_SELECTOR_FLAGS = 'grl';

const THRESHOLD_HEADER_RE = /^(-?\d+%?)(?:,(-?\d+%?),(-?\d+%?))? *of:/i;
const MALFORMED_THRESHOLD_RE = /^-?\d+%?(?:,-?\d*%?)+ *of:/i;

/** Stable key identifying a host or host,service leaf for What-If overrides. */
export function bpLeafKey(hostName: string, serviceDesc?: string): string {
  return serviceDesc ? `${hostName},${serviceDesc}` : hostName;
}

/** Normalizes any Nagios/Shinken host or service state string to a BPServiceState. */
export function normalizeBPState(raw: string | undefined): BPServiceState {
  switch ((raw ?? '').trim().toUpperCase()) {
    case 'OK':
    case 'UP':
    case '0':
      return 'OK';
    case 'WARNING':
    case 'WARN':
    case '1':
      return 'WARNING';
    case 'CRITICAL':
    case 'CRIT':
    case 'DOWN':
    case 'UNREACHABLE':
    case '2':
      return 'CRITICAL';
    default:
      return 'UNKNOWN';
  }
}

/**
 * Cycles local What-If override state for a leaf:
 * LIVE (undefined) → CRITICAL → WARNING → OK → LIVE (undefined).
 */
export function nextWhatIfOverride(
  current: BPOverrideState | undefined,
): BPOverrideState | undefined {
  if (current === undefined) return 'CRITICAL';
  switch (current) {
    case 'CRITICAL':
      return 'WARNING';
    case 'WARNING':
      return 'OK';
    case 'OK':
      return undefined;
    default:
      return assertNever(current, 'BPOverrideState');
  }
}

/** Mirrors `internal/domain/states.go` ServiceState.Severity(): OK(0) < UNKNOWN(2) < WARNING(3) < CRITICAL(4). */
export function bpStateSeverity(state: BPServiceState): number {
  switch (state) {
    case 'OK':
      return 0;
    case 'UNKNOWN':
      return 2;
    case 'WARNING':
      return 3;
    case 'CRITICAL':
      return 4;
    default:
      return assertNever(state, 'BPServiceState');
  }
}

/** Mirrors `internal/bprule/bprule.go` opposite(): OK <-> CRITICAL, WARNING/UNKNOWN stay unchanged. */
export function oppositeBPState(state: BPServiceState): BPServiceState {
  switch (state) {
    case 'OK':
      return 'CRITICAL';
    case 'CRITICAL':
      return 'OK';
    case 'WARNING':
      return 'WARNING';
    case 'UNKNOWN':
      return 'UNKNOWN';
    default:
      return assertNever(state, 'BPServiceState');
  }
}

function formatCount(c: BPRuleCount): string {
  return c.percent ? `${c.n}%` : String(c.n);
}

function countReached(c: BPRuleCount, found: number, total: number): boolean {
  let n = c.n;
  if (c.percent) {
    if (n < 0) n = Math.max(100 + n, 0);
    return found * 100 >= n * total;
  }
  if (n === 0) {
    n = total;
  } else if (n < 0) {
    n = Math.max(total + n, 0);
  }
  return found >= n;
}

interface Tally {
  ok: number;
  warn: number;
  crit: number;
  unknown: number;
}

function tallyStates(states: readonly BPServiceState[]): Tally {
  const res: Tally = { ok: 0, warn: 0, crit: 0, unknown: 0 };
  for (const s of states) {
    switch (s) {
      case 'OK':
        res.ok += 1;
        break;
      case 'WARNING':
        res.warn += 1;
        break;
      case 'CRITICAL':
        res.crit += 1;
        break;
      case 'UNKNOWN':
        res.unknown += 1;
        break;
      default:
        assertNever(s, 'BPServiceState');
    }
  }
  return res;
}

function judgeThreshold(
  node: Extract<BPRuleAstNode, { readonly kind: 'threshold' }>,
  tally: Tally,
): BPServiceState {
  const total = tally.ok + tally.warn + tally.crit + tally.unknown;
  if (total === 0) return 'UNKNOWN';

  if (node.list) {
    if (countReached(node.ok, tally.ok, total)) return 'OK';
    if (countReached(node.ok, tally.ok + tally.warn, total)) return 'WARNING';
    if (countReached(node.ok, tally.ok + tally.warn + tally.unknown, total)) return 'UNKNOWN';
    return 'CRITICAL';
  }

  const warning: BPRuleCount = node.warning ?? { n: 0, percent: false };
  const critical: BPRuleCount = node.critical ?? { n: 0, percent: false };
  if (countReached(critical, tally.crit, total)) return 'CRITICAL';
  if (countReached(warning, tally.warn + tally.crit, total)) return 'WARNING';
  if (countReached(node.ok, tally.ok, total) || node.triple) return 'OK';
  if (tally.crit > 0) return 'CRITICAL';
  if (tally.unknown > 0) return 'UNKNOWN';
  return 'WARNING';
}

function splitSelector(
  pattern: string,
  flags: string,
): { readonly flag: string; readonly value: string } | null {
  const colon = pattern.indexOf(':');
  if (colon <= 0) return null;
  const head = pattern.slice(0, colon);
  const value = pattern.slice(colon + 1).trim();
  for (let i = 0; i < head.length; i += 1) {
    const ch = head[i];
    if (ch === undefined || !flags.includes(ch)) return null;
  }
  for (let i = 0; i < flags.length; i += 1) {
    const flag = flags[i];
    if (flag !== undefined && head.includes(flag)) {
      return { flag, value };
    }
  }
  return null;
}

function readCodePoint(str: string, pos: number): { readonly cp: number; readonly width: number } | null {
  const cp = str.codePointAt(pos);
  if (cp === undefined) return null;
  return { cp, width: cp > 0xffff ? 2 : 1 };
}

function readClassRune(
  pattern: string,
  pos: number,
): { readonly cp: number; readonly width: number } | null {
  if (pos >= pattern.length) return null;
  if (pattern[pos] === '\\') {
    const escaped = readCodePoint(pattern, pos + 1);
    if (!escaped) return null;
    return { cp: escaped.cp, width: 1 + escaped.width };
  }
  return readCodePoint(pattern, pos);
}

/**
 * Matches a single Unicode code point `r` against a `[...]` character class starting at
 * `pattern[start] === '['` (supporting ranges `a-z`, negation `!`/`^`, and `\` escapes),
 * mirroring Go's `internal/bprule.matchCharClass`.
 */
function matchCharClass(
  pattern: string,
  start: number,
  r: number,
): { readonly nextIndex: number; readonly matched: boolean; readonly valid: boolean } {
  const pn = pattern.length;
  let i = start + 1;
  if (i >= pn) return { nextIndex: start, matched: false, valid: false };

  let negated = false;
  if (pattern[i] === '!' || pattern[i] === '^') {
    negated = true;
    i += 1;
  }
  if (i >= pn) return { nextIndex: start, matched: false, valid: false };

  let matched = false;
  let first = true;
  while (i < pn) {
    if (pattern[i] === ']' && !first) {
      if (negated) matched = !matched;
      return { nextIndex: i + 1, matched, valid: true };
    }
    first = false;

    const lo = readClassRune(pattern, i);
    if (!lo) return { nextIndex: start, matched: false, valid: false };
    i += lo.width;

    if (i + 1 < pn && pattern[i] === '-' && pattern[i + 1] !== ']') {
      const hi = readClassRune(pattern, i + 1);
      if (!hi || lo.cp > hi.cp) {
        return { nextIndex: start, matched: false, valid: false };
      }
      i += 1 + hi.width;
      if (r >= lo.cp && r <= hi.cp) {
        matched = true;
      }
      continue;
    }

    if (r === lo.cp) {
      matched = true;
    }
  }
  return { nextIndex: start, matched: false, valid: false };
}

function hasGlobWildcard(pattern: string): boolean {
  if (/[*?\\]/.test(pattern)) return true;
  for (let i = 0; i < pattern.length; i += 1) {
    if (pattern[i] === '[' && matchCharClass(pattern, i, 0).valid) {
      return true;
    }
  }
  return false;
}

function refSelectsMany(hostPattern: string, servicePattern: string): boolean {
  if (hasGlobWildcard(hostPattern) || hasGlobWildcard(servicePattern)) return true;
  if (splitSelector(hostPattern, HOST_SELECTOR_FLAGS) !== null) return true;
  if (splitSelector(servicePattern, SERVICE_SELECTOR_FLAGS) !== null) return true;
  return false;
}

/**
 * Non-backtracking `bp_rule` wildcard glob matcher supporting `*`, `?`, `[...]` character classes
 * (ranges `a-z`, `!`/`^` negation, `\` escapes inside classes), and `\*`, `\?`, `\[`, `\\` escapes,
 * mirroring Go's `internal/bprule.MatchBPGlob`.
 */
export function matchSimpleGlob(pattern: string, value: string): boolean {
  let pi = 0;
  let vi = 0;
  let starPi = -1;
  let starVi = 0;
  const pn = pattern.length;
  const vn = value.length;

  while (vi < vn) {
    if (pi < pn) {
      const pb = pattern[pi];
      if (pb === '*') {
        starPi = pi;
        starVi = vi;
        pi += 1;
        continue;
      }
      const vr = readCodePoint(value, vi);
      if (vr) {
        if (pb === '\\' && pi + 1 < pn) {
          const pr = readCodePoint(pattern, pi + 1);
          if (pr && pr.cp === vr.cp) {
            pi += 1 + pr.width;
            vi += vr.width;
            continue;
          }
        } else if (pb === '[') {
          const cls = matchCharClass(pattern, pi, vr.cp);
          if (cls.valid) {
            if (cls.matched) {
              pi = cls.nextIndex;
              vi += vr.width;
              continue;
            }
          } else if (vr.cp === '['.charCodeAt(0)) {
            pi += 1;
            vi += vr.width;
            continue;
          }
        } else {
          const pr = readCodePoint(pattern, pi);
          if (pr && (pr.cp === '?'.charCodeAt(0) || pr.cp === vr.cp)) {
            pi += pr.width;
            vi += vr.width;
            continue;
          }
        }
      }
    }
    if (starPi >= 0) {
      pi = starPi + 1;
      const step = readCodePoint(value, starVi);
      starVi += step ? step.width : 1;
      vi = starVi;
      continue;
    }
    return false;
  }
  while (pi < pn && pattern[pi] === '*') {
    pi += 1;
  }
  return pi === pn;
}

function isSpaceChar(ch: string | undefined): boolean {
  return ch !== undefined && /\s/.test(ch);
}

class BPRuleParser {
  private readonly src: string;
  private pos = 0;
  private depth = 0;

  constructor(src: string) {
    this.src = src.trim();
  }

  parse(): ParseBPRuleResult {
    if (this.src.length === 0) {
      return { ok: false, error: 'Empty bp_rule expression', position: 0 };
    }
    try {
      const root = this.parseOr();
      this.skipWS();
      if (this.pos < this.src.length) {
        return {
          ok: false,
          error: `Unexpected token "${this.src.slice(this.pos)}" at position ${this.pos}`,
          position: this.pos,
        };
      }
      return { ok: true, root };
    } catch (err) {
      return {
        ok: false,
        error: err instanceof Error ? err.message : 'Invalid bp_rule expression',
        position: this.pos,
      };
    }
  }

  private enterDepth(): void {
    this.depth += 1;
    if (this.depth > MAX_PARSE_DEPTH) {
      throw new Error(`bp_rule nesting depth exceeds maximum of ${MAX_PARSE_DEPTH}`);
    }
  }

  private leaveDepth(): void {
    this.depth -= 1;
  }

  private skipWS(): void {
    while (this.pos < this.src.length && isSpaceChar(this.src[this.pos])) {
      this.pos += 1;
    }
  }

  private peek(): string {
    this.skipWS();
    return this.pos < this.src.length ? (this.src[this.pos] ?? '') : '';
  }

  private parseOr(): BPRuleAstNode {
    const left = this.parseAnd();
    if (this.peek() !== '|') return left;
    const children: BPRuleAstNode[] = [left];
    while (this.peek() === '|') {
      this.pos += 1;
      children.push(this.parseAnd());
    }
    return { kind: 'or', children };
  }

  private parseAnd(): BPRuleAstNode {
    const left = this.parseUnary();
    if (this.peek() !== '&') return left;
    const children: BPRuleAstNode[] = [left];
    while (this.peek() === '&') {
      this.pos += 1;
      children.push(this.parseUnary());
    }
    return { kind: 'and', children };
  }

  private parseUnary(): BPRuleAstNode {
    this.skipWS();
    if (this.pos >= this.src.length) {
      throw new Error('Unexpected end of bp_rule expression');
    }
    const ch = this.src[this.pos];
    if (ch === '!') {
      this.enterDepth();
      try {
        this.pos += 1;
        return { kind: 'not', child: this.parseUnary() };
      } finally {
        this.leaveDepth();
      }
    }
    if (ch === '(') {
      this.enterDepth();
      try {
        this.pos += 1;
        const inner = this.parseOr();
        if (this.peek() !== ')') {
          throw new Error(`Missing closing ')' at position ${this.pos}`);
        }
        this.pos += 1;
        return inner;
      } finally {
        this.leaveDepth();
      }
    }

    const header = this.tryParseThresholdHeader();
    if (header !== null) {
      this.enterDepth();
      try {
        return this.parseThresholdBody(header);
      } finally {
        this.leaveDepth();
      }
    }

    return this.parseRef();
  }

  private parseCountToken(raw: string): BPRuleCount {
    const percent = raw.endsWith('%');
    const numStr = percent ? raw.slice(0, -1) : raw;
    const n = Number.parseInt(numStr, 10);
    if (!Number.isSafeInteger(n) || n > 2147483647 || n < -2147483648) {
      throw new Error(`Invalid threshold count "${raw}"`);
    }
    return { n, percent };
  }

  private tryParseThresholdHeader(): {
    readonly ok: BPRuleCount;
    readonly warning?: BPRuleCount;
    readonly critical?: BPRuleCount;
    readonly triple: boolean;
    readonly header: string;
  } | null {
    this.skipWS();
    const rest = this.src.slice(this.pos);
    if (rest.length === 0) return null;
    const first = rest[0] ?? '';
    if (first !== '-' && (first < '0' || first > '9')) return null;

    const match = THRESHOLD_HEADER_RE.exec(rest);
    if (match === null) {
      const bad = MALFORMED_THRESHOLD_RE.exec(rest);
      if (bad !== null) {
        throw new Error(`Invalid threshold header "${bad[0]}" (expected N of: or A,B,C of:)`);
      }
      return null;
    }

    const rawOk = match[1];
    if (rawOk === undefined) return null;
    const ok = this.parseCountToken(rawOk);
    const rawWarn = match[2];
    const rawCrit = match[3];
    const triple = rawWarn !== undefined && rawCrit !== undefined;
    const warning = triple ? this.parseCountToken(rawWarn) : undefined;
    const critical = triple ? this.parseCountToken(rawCrit) : undefined;
    const header = triple && warning && critical
      ? `${formatCount(ok)},${formatCount(warning)},${formatCount(critical)}`
      : formatCount(ok);

    this.pos += match[0].length;
    return { ok, warning, critical, triple, header };
  }

  private itemsAreList(): boolean {
    let depth = 0;
    let commas = 0;
    let cuts = 0;
    let loose = false;
    let most = 0;

    for (let i = this.pos; i < this.src.length; i += 1) {
      const ch = this.src[i];
      if (ch === '(') {
        depth += 1;
      } else if (ch === ')') {
        if (depth === 0) break;
        depth -= 1;
        if (depth === 0 && this.src.slice(i + 1).trimStart().startsWith(',')) {
          loose = true;
        }
      } else if (ch === ',' && depth === 0) {
        commas += 1;
        if (commas > most) most = commas;
        const nextChar = this.src[i + 1];
        if (nextChar === ' ' || nextChar === '\t') {
          if (cuts === 0 && !/[&|]/.test(this.src.slice(i))) {
            loose = true;
          }
        }
        const nextTrimmed = this.src.slice(i + 1).trimStart();
        if (nextTrimmed.startsWith('(') || nextTrimmed.startsWith('!')) {
          loose = true;
        }
      } else if ((ch === '&' || ch === '|') && depth === 0) {
        cuts += 1;
        commas = 0;
      }
    }
    return loose || most > 1;
  }

  private parseThresholdBody(parsed: {
    readonly ok: BPRuleCount;
    readonly warning?: BPRuleCount;
    readonly critical?: BPRuleCount;
    readonly triple: boolean;
    readonly header: string;
  }): BPRuleAstNode {
    const children: BPRuleAstNode[] = [];
    const list = this.itemsAreList();

    if (!list) {
      for (;;) {
        children.push(this.parseUnary());
        const next = this.peek();
        if (next !== '&' && next !== '|') break;
        this.pos += 1;
      }
    } else {
      if (!parsed.ok.percent && parsed.ok.n === 0) {
        throw new Error('Threshold count must be positive, got 0');
      }
      for (;;) {
        children.push(this.parseThresholdItem());
        if (this.peek() !== ',') break;
        this.pos += 1;
      }
    }

    if (!parsed.triple && !parsed.ok.percent && parsed.ok.n > children.length) {
      const hasMulti = children.some(
        (child) =>
          unwrapWildcardRef(child) !== null && (list || children.length === 1),
      );
      if (!hasMulti) {
        throw new Error(`Threshold ${parsed.ok.n} exceeds item count ${children.length}`);
      }
    }

    return {
      kind: 'threshold',
      ok: parsed.ok,
      warning: parsed.warning,
      critical: parsed.critical,
      triple: parsed.triple,
      list,
      header: parsed.header,
      children,
    };
  }

  private parseThresholdItem(): BPRuleAstNode {
    this.skipWS();
    if (this.pos >= this.src.length) {
      throw new Error('Unexpected end of threshold expression');
    }
    const ch = this.src[this.pos];
    if (ch === '(') {
      this.enterDepth();
      try {
        this.pos += 1;
        const inner = this.parseOr();
        if (this.peek() !== ')') {
          throw new Error(`Missing closing ')' in threshold item at position ${this.pos}`);
        }
        this.pos += 1;
        return inner;
      } finally {
        this.leaveDepth();
      }
    }
    if (ch === '!') {
      this.enterDepth();
      try {
        this.pos += 1;
        return { kind: 'not', child: this.parseThresholdItem() };
      } finally {
        this.leaveDepth();
      }
    }
    const nested = this.tryParseThresholdHeader();
    if (nested !== null) {
      this.enterDepth();
      try {
        return this.parseThresholdBody(nested);
      } finally {
        this.leaveDepth();
      }
    }
    return this.parseThresholdRef();
  }

  private isTightServiceComma(): boolean {
    if (this.pos >= this.src.length || this.src[this.pos] !== ',') return false;
    const next = this.src[this.pos + 1];
    if (next === undefined) return false;
    if (
      isSpaceChar(next) ||
      next === '&' ||
      next === '|' ||
      next === '(' ||
      next === ')' ||
      next === '!' ||
      next === ','
    ) {
      return false;
    }
    return true;
  }

  private parseThresholdRef(): BPRuleAstNode {
    const hostPattern = this.readAtom();
    let servicePattern = '';
    if (this.isTightServiceComma()) {
      this.pos += 1;
      servicePattern = this.readAtom();
    }
    const raw = servicePattern ? `${hostPattern},${servicePattern}` : hostPattern;
    return { kind: 'ref', hostPattern, servicePattern, raw };
  }

  private parseRef(): BPRuleAstNode {
    let hostPattern = '';
    let servicePattern = '';
    if (this.peek() !== ',') {
      hostPattern = this.readAtom();
    }
    if (this.peek() === ',') {
      this.pos += 1;
      servicePattern = this.readAtom();
    }
    const raw = servicePattern ? `${hostPattern},${servicePattern}` : hostPattern;
    return { kind: 'ref', hostPattern, servicePattern, raw };
  }

  private readAtom(): string {
    this.skipWS();
    const start = this.pos;
    while (this.pos < this.src.length) {
      const ch = this.src[this.pos];
      if (
        ch === '&' ||
        ch === '|' ||
        ch === '(' ||
        ch === ')' ||
        ch === '!' ||
        ch === ','
      ) {
        break;
      }
      this.pos += 1;
    }
    const raw = this.src.slice(start, this.pos).trim();
    if (raw.length === 0) {
      throw new Error(`Expected identifier at position ${start}`);
    }
    return raw;
  }
}

function unwrapWildcardRef(
  node: BPRuleAstNode,
): { readonly ref: Extract<BPRuleAstNode, { readonly kind: 'ref' }>; readonly negations: number } | null {
  let cur: BPRuleAstNode = node;
  let negations = 0;
  while (cur.kind === 'not') {
    negations += 1;
    cur = cur.child;
  }
  if (cur.kind !== 'ref') return null;
  if (!refSelectsMany(cur.hostPattern, cur.servicePattern)) return null;
  return { ref: cur, negations };
}

/** Parses a Nagios/Shinken `bp_rule` string into an immutable AST. */
export function parseBPRule(input: string): ParseBPRuleResult {
  return new BPRuleParser(input).parse();
}

function matchPatternPart(pattern: string, value: string, flags: string): boolean {
  if (pattern === '') return value === '';
  const sel = splitSelector(pattern, flags);
  if (sel !== null) {
    if (sel.flag === 'r') {
      try {
        return new RegExp(`^(?:${sel.value})`).test(value);
      } catch {
        return false;
      }
    }
    // Group/label/template memberships are already expanded server-side in preview.dependencies.
    return value !== '';
  }
  if (hasGlobWildcard(pattern)) {
    return matchSimpleGlob(pattern, value);
  }
  return pattern === value;
}

function expandRefAgainstDependencies(
  ref: Extract<BPRuleAstNode, { readonly kind: 'ref' }>,
  dependencies: readonly BPRuleDependencyInput[],
  boundHost: string,
): readonly BPRuleDependencyInput[] {
  const hostPattern = ref.hostPattern || boundHost;
  const servicePattern = ref.servicePattern;
  return dependencies.filter((dep) => {
    const depSvc = dep.service_desc ?? '';
    if (servicePattern === '') {
      if (depSvc !== '' && splitSelector(hostPattern, HOST_SELECTOR_FLAGS)?.flag !== 'g') {
        return false;
      }
      return matchPatternPart(hostPattern, dep.host_name, HOST_SELECTOR_FLAGS);
    }
    return (
      depSvc !== '' &&
      matchPatternPart(hostPattern, dep.host_name, HOST_SELECTOR_FLAGS) &&
      matchPatternPart(servicePattern, depSvc, SERVICE_SELECTOR_FLAGS)
    );
  });
}

function buildLeafNode(
  id: string,
  hostName: string,
  serviceDesc: string | undefined,
  rawLabel: string,
  isConcrete: boolean,
  liveMap: ReadonlyMap<string, BPServiceState>,
  overrides: Readonly<Record<string, BPOverrideState>>,
): EvaluatedBPLeafNode {
  const leafKey = isConcrete ? bpLeafKey(hostName, serviceDesc) : rawLabel;
  const foundLive = liveMap.get(leafKey);
  const liveState: BPServiceState = foundLive ?? 'UNKNOWN';
  const override = overrides[leafKey];
  const state: BPServiceState = override ?? liveState;
  const label = isConcrete ? (serviceDesc ? `${hostName} / ${serviceDesc}` : hostName) : rawLabel;
  return {
    kind: 'leaf',
    id,
    label,
    leafKey,
    hostName,
    serviceDesc,
    isConcrete,
    matchedLive: foundLive !== undefined,
    liveState,
    state,
    override,
    simulated: override !== undefined,
  };
}

function evalAndStates(states: readonly BPServiceState[]): BPServiceState {
  let worst: BPServiceState = 'OK';
  for (const s of states) {
    if (bpStateSeverity(s) > bpStateSeverity(worst)) {
      worst = s;
      if (worst === 'CRITICAL') return 'CRITICAL';
    }
  }
  return worst;
}

function evalOrStates(states: readonly BPServiceState[]): BPServiceState {
  if (states.length === 0) return 'UNKNOWN';
  let best: BPServiceState = 'CRITICAL';
  let first = true;
  for (const s of states) {
    if (first || bpStateSeverity(s) < bpStateSeverity(best)) {
      best = s;
      first = false;
      if (best === 'OK') return 'OK';
    }
  }
  return best;
}

function wrapNegatedLeaf(
  baseId: string,
  leaf: EvaluatedBPLeafNode,
  negations: number,
): EvaluatedBPNode {
  let cur: EvaluatedBPNode = leaf;
  for (let i = 0; i < negations; i += 1) {
    cur = {
      kind: 'not',
      id: `${baseId}.not${i}`,
      gateLabel: 'NOT',
      okCount: cur.state === 'OK' ? 1 : 0,
      totalCount: 1,
      liveState: oppositeBPState(cur.liveState),
      state: oppositeBPState(cur.state),
      simulated: cur.simulated,
      children: [cur],
    };
  }
  return cur;
}

function lookupResolvedRef(
  ref: Extract<BPRuleAstNode, { readonly kind: 'ref' }>,
  resolvedRefs: BPRuleResolvedRefs | undefined,
  boundHost: string,
): readonly BPRuleDependencyInput[] | undefined {
  if (!resolvedRefs) return undefined;
  if (Object.hasOwn(resolvedRefs, ref.raw)) {
    return resolvedRefs[ref.raw] ?? [];
  }
  if (ref.hostPattern === '' && boundHost !== '') {
    const boundKey = ref.servicePattern ? `${boundHost},${ref.servicePattern}` : boundHost;
    if (Object.hasOwn(resolvedRefs, boundKey)) {
      return resolvedRefs[boundKey] ?? [];
    }
  }
  return undefined;
}

function resolveRefMembers(
  ref: Extract<BPRuleAstNode, { readonly kind: 'ref' }>,
  dependencies: readonly BPRuleDependencyInput[],
  resolvedRefs: BPRuleResolvedRefs | undefined,
  boundHost: string,
): readonly BPRuleDependencyInput[] {
  const fromServer = lookupResolvedRef(ref, resolvedRefs, boundHost);
  if (fromServer !== undefined) return fromServer;
  return expandRefAgainstDependencies(ref, dependencies, boundHost);
}

function evaluateNode(
  node: BPRuleAstNode,
  id: string,
  dependencies: readonly BPRuleDependencyInput[],
  liveMap: ReadonlyMap<string, BPServiceState>,
  overrides: Readonly<Record<string, BPOverrideState>>,
  boundHost: string,
  resolvedRefs: BPRuleResolvedRefs | undefined,
): EvaluatedBPNode {
  switch (node.kind) {
    case 'ref': {
      const hostName = node.hostPattern || boundHost;
      const serviceDesc = node.servicePattern || undefined;
      if (!refSelectsMany(node.hostPattern, node.servicePattern)) {
        return buildLeafNode(
          id,
          hostName,
          serviceDesc,
          node.raw,
          hostName !== '',
          liveMap,
          overrides,
        );
      }

      const matched = resolveRefMembers(node, dependencies, resolvedRefs, boundHost);
      if (matched.length === 0) {
        return buildLeafNode(id, hostName, serviceDesc, node.raw, false, liveMap, overrides);
      }
      if (matched.length === 1) {
        const only = matched[0];
        if (only) {
          return buildLeafNode(
            id,
            only.host_name,
            only.service_desc || undefined,
            node.raw,
            true,
            liveMap,
            overrides,
          );
        }
      }
      const children = matched.map((dep, idx) => {
        const depSvc = dep.service_desc || undefined;
        return buildLeafNode(
          `${id}.${idx}`,
          dep.host_name,
          depSvc,
          bpLeafKey(dep.host_name, depSvc),
          true,
          liveMap,
          overrides,
        );
      });
      const liveState = evalAndStates(children.map((c) => c.liveState));
      const state = evalAndStates(children.map((c) => c.state));
      return {
        kind: 'and',
        id,
        gateLabel: node.raw,
        okCount: children.filter((c) => c.state === 'OK').length,
        totalCount: children.length,
        liveState,
        state,
        simulated: children.some((c) => c.simulated),
        children,
      };
    }

    case 'not': {
      const child = evaluateNode(
        node.child,
        `${id}.0`,
        dependencies,
        liveMap,
        overrides,
        boundHost,
        resolvedRefs,
      );
      return {
        kind: 'not',
        id,
        gateLabel: 'NOT',
        okCount: child.state === 'OK' ? 1 : 0,
        totalCount: 1,
        liveState: oppositeBPState(child.liveState),
        state: oppositeBPState(child.state),
        simulated: child.simulated,
        children: [child],
      };
    }

    case 'and': {
      const children = node.children.map((c, idx) =>
        evaluateNode(c, `${id}.${idx}`, dependencies, liveMap, overrides, boundHost, resolvedRefs),
      );
      return {
        kind: 'and',
        id,
        gateLabel: 'AND',
        okCount: children.filter((c) => c.state === 'OK').length,
        totalCount: children.length,
        liveState: evalAndStates(children.map((c) => c.liveState)),
        state: evalAndStates(children.map((c) => c.state)),
        simulated: children.some((c) => c.simulated),
        children,
      };
    }

    case 'or': {
      const children = node.children.map((c, idx) =>
        evaluateNode(c, `${id}.${idx}`, dependencies, liveMap, overrides, boundHost, resolvedRefs),
      );
      return {
        kind: 'or',
        id,
        gateLabel: 'OR',
        okCount: children.filter((c) => c.state === 'OK').length,
        totalCount: children.length,
        liveState: evalOrStates(children.map((c) => c.liveState)),
        state: evalOrStates(children.map((c) => c.state)),
        simulated: children.some((c) => c.simulated),
        children,
      };
    }

    case 'threshold': {
      const children: EvaluatedBPNode[] = [];
      for (let i = 0; i < node.children.length; i += 1) {
        if (children.length >= MAX_THRESHOLD_CHILDREN) break;
        const rawChild = node.children[i];
        if (!rawChild) continue;
        const unwrapped = unwrapWildcardRef(rawChild);
        if (unwrapped !== null && (node.list || node.children.length === 1)) {
          const matched = resolveRefMembers(unwrapped.ref, dependencies, resolvedRefs, boundHost);
          if (matched.length > 0) {
            const remaining = MAX_THRESHOLD_CHILDREN - children.length;
            const capped = matched.slice(0, remaining);
            for (let j = 0; j < capped.length; j += 1) {
              const dep = capped[j];
              if (!dep) continue;
              const depSvc = dep.service_desc || undefined;
              const leafId = `${id}.${i}.${j}`;
              const leaf = buildLeafNode(
                leafId,
                dep.host_name,
                depSvc,
                bpLeafKey(dep.host_name, depSvc),
                true,
                liveMap,
                overrides,
              );
              children.push(wrapNegatedLeaf(leafId, leaf, unwrapped.negations));
            }
            continue;
          }
        }
        children.push(
          evaluateNode(
            rawChild,
            `${id}.${i}`,
            dependencies,
            liveMap,
            overrides,
            boundHost,
            resolvedRefs,
          ),
        );
      }

      const liveState = judgeThreshold(node, tallyStates(children.map((c) => c.liveState)));
      const state = judgeThreshold(node, tallyStates(children.map((c) => c.state)));
      return {
        kind: 'threshold',
        id,
        gateLabel: `${node.header} of:`,
        requiredLabel: node.header,
        okCount: children.filter((c) => c.state === 'OK').length,
        totalCount: children.length,
        liveState,
        state,
        simulated: children.some((c) => c.simulated),
        children,
      };
    }

    default:
      return assertNever(node, 'BPRuleAstNode');
  }
}

/**
 * Evaluates a parsed `bp_rule` AST against live preview dependencies, optional server-resolved
 * selector/glob mappings (`resolvedRefs`), and optional local What-If overrides, returning an
 * immutable tree with live + simulated states and quorum counts.
 */
export function evaluateBPRuleTree(
  root: BPRuleAstNode,
  dependencies: readonly BPRuleDependencyInput[],
  overrides: Readonly<Record<string, BPOverrideState>> = {},
  boundHost = '',
  resolvedRefs?: BPRuleResolvedRefs,
): EvaluatedBPNode {
  const liveMap = new Map<string, BPServiceState>();
  for (const dep of dependencies) {
    const key = bpLeafKey(dep.host_name, dep.service_desc || undefined);
    liveMap.set(key, normalizeBPState(dep.state));
  }
  if (resolvedRefs) {
    for (const members of Object.values(resolvedRefs)) {
      for (const dep of members) {
        const key = bpLeafKey(dep.host_name, dep.service_desc || undefined);
        if (!liveMap.has(key)) {
          liveMap.set(key, normalizeBPState(dep.state));
        }
      }
    }
  }
  return evaluateNode(root, 'root', dependencies, liveMap, overrides, boundHost, resolvedRefs);
}

/** Counts how many leaves in an evaluated tree currently have a What-If override applied. */
export function countActiveOverrides(
  overrides: Readonly<Record<string, BPOverrideState>>,
): number {
  return Object.keys(overrides).length;
}

/**
 * Inserts a snippet or `host,service` ref at the cursor range of an expression editor, adding
 * a separator space only when abutting adjacent word characters.
 */
export function insertAtCursor(
  source: string,
  insertion: string,
  selectionStart: number,
  selectionEnd: number,
): { readonly next: string; readonly cursor: number } {
  const safeStart = Math.max(0, Math.min(source.length, selectionStart));
  const safeEnd = Math.max(safeStart, Math.min(source.length, selectionEnd));
  const before = source.slice(0, safeStart);
  const after = source.slice(safeEnd);

  const needsLeadSpace =
    before.length > 0 &&
    !/[\s(!,]$/.test(before) &&
    !/^[\s),!]/.test(insertion);
  const needsTrailSpace =
    after.length > 0 &&
    !/^[\s),!]/.test(after) &&
    !/[\s(!,]$/.test(insertion);

  const prefix = needsLeadSpace ? ' ' : '';
  const suffix = needsTrailSpace ? ' ' : '';
  const inserted = `${prefix}${insertion}${suffix}`;
  const next = `${before}${inserted}${after}`;
  return { next, cursor: before.length + prefix.length + insertion.length };
}
