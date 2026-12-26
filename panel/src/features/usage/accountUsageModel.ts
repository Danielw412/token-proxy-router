/** Calculations behind Reports → Account usage. No React and no clock, so all of it is unit tested. */

import { DAY_MS, HOUR_MS } from '@/features/quota/chart/chartModel';
import type { AccountUsage, QuotaWindow, UsageBenchmark } from '@/services/api/tpr';

/** `claude-opus-5-6` → `Opus 5.6`, `gpt-6.3-astra` → `GPT-6.3 Astra`. Anything else stays as it is. */
export function modelName(id: string): string {
  const claude = /^claude-([a-z]+)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?$/.exec(id);
  if (claude) {
    const version = claude[3] ? `${claude[2]}.${claude[3]}` : claude[2];
    return `${claude[1][0].toUpperCase()}${claude[1].slice(1)} ${version}`;
  }
  const gpt = /^gpt-(\d+(?:\.\d+)?)((?:-[a-z]+)*)$/.exec(id);
  if (!gpt) return id;
  const words = gpt[2].split('-').filter(Boolean);
  return [`GPT-${gpt[1]}`, ...words.map((w) => w[0].toUpperCase() + w.slice(1))].join(' ');
}

/** At or below this, an account is as good as spent, even when nothing is using it now. */
export const LOW_PERCENT = 10;

export const isLow = (w: AccountUsage['weekly']) =>
  w?.remaining != null && w.remaining <= LOW_PERCENT;

/** Accounts that run out come first, soonest first, then the ones with the least left. */
export function byUrgency(accounts: AccountUsage[]): AccountUsage[] {
  const rank = (a: AccountUsage) => {
    const windows = [a.session, a.weekly].filter((w) => w !== null);
    const ends = windows.flatMap((w) => (w.emptyAt ? [Date.parse(w.emptyAt)] : []));
    if (ends.length) return Math.min(...ends) - 1e15;
    return Math.min(...windows.map((w) => w.remaining ?? 101), 102);
  };
  return [...accounts].sort((a, b) => rank(a) - rank(b));
}

/** The limit that runs out first at the current pace, over every account. */
export function firstToRunOut(accounts: AccountUsage[]) {
  return accounts
    .flatMap((account) =>
      (['session', 'weekly'] as const).flatMap((window) => {
        const emptyAt = account[window]?.emptyAt;
        return emptyAt ? [{ account, window, at: Date.parse(emptyAt) }] : [];
      })
    )
    .sort((a, b) => a.at - b.at)[0];
}

/** API value against what the same plans cost for the tracked part of the period. */
export function periodValue(accounts: AccountUsage[], from: number, to: number) {
  const starts = accounts.flatMap((a) => a.series.map((p) => Date.parse(p.at)));
  if (!starts.length) return null;
  const since = Math.max(from, Math.min(...starts));
  const days = Math.max(1, (to - since) / DAY_MS);
  const priced = accounts.filter((a) => a.planPrice !== null);
  const value = priced.reduce((sum, a) => sum + a.cost, 0);
  const monthly = priced.reduce((sum, a) => sum + (a.planPrice ?? 0), 0);
  const price = monthly * ((days * 12) / 365);
  return value > 0 && price > 0 ? { value, price, monthly, since, multiple: value / price } : null;
}

const EFFORTS = ['minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra'];
const effortRank = (effort: string) => (EFFORTS.indexOf(effort) + 100) % 100;

/** A level needs this many past requests to be predicted. */
const MIN_REQUESTS = 20;
const MAX_MODELS = 3;

export interface LeftRow {
  model: string;
  effort: string;
  tier: string;
  /** Requests left, one entry per counted account, in the order given. */
  parts: Array<{ account: AccountUsage; requests: number; pace: number; limit: QuotaWindow }>;
  requests: number;
  /** Hours of work it is still enough for; null when there is no pace to go by. */
  lasts: number | null;
  /** What that is worth at API prices, or null without a price, and in tokens. */
  value: number | null;
  tokens: number;
  /** Past requests, and the hours they ran, that the prediction rests on. */
  past: number;
  pastHours: number;
  cost: number;
}

export interface ProviderLeft {
  provider: string;
  accounts: AccountUsage[];
  /** Accounts without enough readings to say what their balance is worth. */
  unknown: AccountUsage[];
  /** Accounts that get no work now, because they are turned off or failing. */
  off: AccountUsage[];
  models: Array<{ model: string; rows: LeftRow[] }>;
  /** The level used most. */
  main: LeftRow | undefined;
  /**
   * When the first counted account gets new quota: the reset of the limit that holds it
   * back. A new 5-hour window is no help to an account whose week is nearly used up.
   */
  next: { account: AccountUsage; limit: QuotaWindow; at: number } | null;
  /** Nothing is in use now, so `lasts` goes by the usual pace of past days. */
  usual: boolean;
  /** No counted account has a 5-hour limit, so the 5-hour view shows the week. */
  weekOnly: boolean;
}

type Limit = NonNullable<AccountUsage['weekly']>;

/** What TPR may still use of a limit, in percent: the balance without what the user reserved. */
const free = (w: Limit, left = w.remaining) => Math.max(0, (left ?? 0) - w.reserved);

/** The same at API prices. */
const freeCost = (w: Limit, left = w.remaining) =>
  w.remaining && w.remainingCost
    ? (w.remainingCost * free(w, left ?? w.remaining)) / w.remaining
    : 0;

/**
 * What the balance of an account is still enough for at one level, from how much quota the
 * same kind of request used before on this plan. Without that, from what it costs at API
 * prices. In the 5-hour view the week counts too: the smaller of the two is what is left.
 * Quota the user reserved does not count.
 */
function requestsLeft(
  a: AccountUsage,
  level: Workload,
  benchmarks: UsageBenchmark[],
  window: QuotaWindow
) {
  const limits = window === 'session' ? (['session', 'weekly'] as const) : (['weekly'] as const);
  const left: Array<{ requests: number; pace: number; limit: QuotaWindow }> = [];
  // The pace is the quota used an hour, in requests of this level.
  const add = (w: Limit, limit: QuotaWindow, requests: number) =>
    left.push({ requests, limit, pace: free(w) ? (requests * w.burn) / free(w) : 0 });
  for (const name of limits) {
    const w = a[name];
    if (!w) continue;
    if (w.remaining === null) return null;
    const past = benchmarks.find(
      (b) =>
        b.window === name &&
        b.provider === a.provider &&
        b.plan === a.plan &&
        b.model === level.model &&
        b.effort === level.effort &&
        b.tier === level.tier
    );
    if (past?.requestsPerWindow) add(w, name, (past.requestsPerWindow * free(w)) / 100);
    else if (w.remainingCost !== null && level.cost > 0 && level.unpriced === 0) {
      add(w, name, (freeCost(w) * level.requests) / level.cost);
    } else return null;
  }
  return left.sort((x, y) => x.requests - y.requests)[0] ?? null;
}

/**
 * What you usually use in an hour, as requests of one level. For the 5-hour window that is
 * an hour you actually work. A week also has nights and days off, so there it is any hour.
 */
function usualPace(
  accounts: AccountUsage[],
  level: LeftRow,
  window: QuotaWindow,
  now: number
): number {
  const hours = new Map<number, number>();
  for (const point of accounts.flatMap((a) => a.series)) {
    const at = Math.floor(Date.parse(point.at) / HOUR_MS);
    const cost = point.models.reduce((sum, m) => sum + m.cost, 0);
    if (cost > 0) hours.set(at, (hours.get(at) ?? 0) + cost);
  }
  if (!hours.size || level.cost <= 0) return 0;
  const cost = [...hours.values()].reduce((sum, value) => sum + value, 0);
  const span = now / HOUR_MS - Math.min(...hours.keys());
  return (
    ((cost / (window === 'session' ? hours.size : Math.max(1, span))) * level.past) / level.cost
  );
}

/** What is left right now for every model and effort level that was used before, by provider. */
export function predictLeft(
  accounts: AccountUsage[],
  benchmarks: UsageBenchmark[],
  window: QuotaWindow,
  now: number
): ProviderLeft[] {
  const current = accounts.filter((a) => a.number > 0);
  const providers = [...new Set(current.map((a) => a.provider))];
  return providers.map((provider) => {
    // Removed accounts still teach what a level uses, but have nothing left to give.
    const own = accounts.filter((a) => a.provider === provider);
    const usable = own.filter((a) => a.usable);
    const levels = mergeWorkloads(own).filter((w) => w.requests >= MIN_REQUESTS);
    const rows: LeftRow[] = [];
    for (const level of levels) {
      const parts = usable.flatMap((account) => {
        const left = requestsLeft(account, level, benchmarks, window);
        return left === null ? [] : [{ account, ...left }];
      });
      if (!parts.length) continue;
      const requests = parts.reduce((sum, p) => sum + p.requests, 0);
      rows.push({
        model: level.model,
        effort: level.effort,
        tier: level.tier,
        parts,
        requests,
        lasts: null,
        value: level.unpriced > 0 ? null : (requests * level.cost) / level.requests,
        tokens: (requests * level.total) / level.requests,
        past: level.requests,
        pastHours: level.durationMs / HOUR_MS,
        cost: level.cost,
      });
    }
    // The same number of requests an hour as now, at another level. The level used most
    // turns the quota used an hour into requests.
    const pace = rows[0]?.parts.reduce((sum, p) => sum + p.pace, 0) ?? 0;
    const counted = new Set(rows.flatMap((row) => row.parts.map((p) => p.account)));
    const next =
      (rows[0]?.parts ?? [])
        .map(({ account, limit }) => ({
          account,
          limit,
          at: Date.parse(account[limit]?.resetAt ?? ''),
        }))
        .filter(({ at }) => at > now)
        .sort((x, y) => x.at - y.at)[0] ?? null;
    const usual = pace === 0;
    const hourly = usual && rows[0] ? usualPace(own, rows[0], window, now) : pace;
    if (hourly > 0) for (const row of rows) row.lasts = row.requests / hourly;
    // Models and the main level keep the order of use, most first.
    const models = [...new Set(rows.map((r) => r.model))].slice(0, MAX_MODELS).map((model) => ({
      model,
      rows: rows
        .filter((r) => r.model === model)
        .sort(
          (x, y) => effortRank(x.effort) - effortRank(y.effort) || x.tier.localeCompare(y.tier)
        ),
    }));
    return {
      provider,
      accounts: usable.filter((a) => counted.has(a)),
      unknown: usable.filter((a) => !counted.has(a)),
      off: own.filter((a) => a.number > 0 && !a.usable),
      models,
      main: rows[0],
      next,
      usual,
      weekOnly: window === 'session' && counted.size > 0 && [...counted].every((a) => !a.session),
    };
  });
}

/** API value that would still be unused when the window resets, at the current pace. */
export function unusedValue(w: AccountUsage['weekly']): number {
  return w ? freeCost(w, w.projected) : 0;
}

/**
 * How to keep an account from running out: the API value of the work it cannot fit before
 * its reset, and the account of the same provider with the most room to take it.
 */
export function relief(accounts: AccountUsage[], short: AccountUsage, window: QuotaWindow) {
  const w = short[window];
  const target = accounts
    .filter((a) => a.provider === short.provider && a !== short && unusedValue(a[window]) > 0)
    .sort((a, b) => unusedValue(b[window]) - unusedValue(a[window]))[0];
  if (!w?.emptyAt || !w.resetAt || !w.remaining || !w.remainingCost || !target) return null;
  const hours = (Date.parse(w.resetAt) - Date.parse(w.emptyAt)) / HOUR_MS;
  const value = (hours * w.burn * w.remainingCost) / w.remaining;
  const room = unusedValue(target[window]);
  if (value <= 0) return null;
  return { target, value, enough: room >= value };
}

/** Three shades per provider, handed out by cost over every account, so a filter never recolours a model. */
export function modelTones(accounts: AccountUsage[]): Map<string, string> {
  const costs = new Map<string, Map<string, number>>();
  for (const account of accounts) {
    const models = costs.get(account.provider) ?? new Map<string, number>();
    for (const w of account.workloads)
      models.set(w.model, (models.get(w.model) ?? 0) + w.cost + w.total / 1e9);
    costs.set(account.provider, models);
  }
  const tones = new Map<string, string>();
  for (const [provider, models] of costs) {
    [...models]
      .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
      .forEach(([model], i) =>
        tones.set(model, i < 3 ? `var(--${provider}-${i + 1})` : 'var(--other-model)')
      );
  }
  return tones;
}

export type Workload = AccountUsage['workloads'][number];

/** The same model, effort and tier on several accounts is one row of the ledger. */
export function mergeWorkloads(accounts: AccountUsage[]): Workload[] {
  const merged = new Map<string, Workload>();
  for (const w of accounts.flatMap((a) => a.workloads)) {
    const key = JSON.stringify([w.model, w.effort, w.tier]);
    const row = merged.get(key);
    if (!row) {
      merged.set(key, { ...w });
      continue;
    }
    for (const k of [
      'requests',
      'failures',
      'input',
      'output',
      'read',
      'created',
      'total',
      'durationMs',
      'cost',
      'unpriced',
    ] as const) {
      row[k] += w[k];
    }
  }
  return [...merged.values()].sort((a, b) => b.cost - a.cost || b.total - a.total);
}

export interface Column {
  at: number;
  models: Array<{ model: string; cost: number; tokens: number }>;
  cost: number;
  tokens: number;
}

/** The start of the hour or day a moment falls in, `offset` being the reader's distance from UTC. */
export const slotStart = (at: number, step: number, offset: number) =>
  Math.floor((at + offset) / step) * step - offset;

/** What the page counts in. */
export const measures = ['time', 'money', 'tokens'] as const;
export type Measure = (typeof measures)[number];

export type Unit = 'hour' | 'day' | 'week' | 'month';

/** Columns wide enough that a period of any length fits about thirty of them. */
export function unitFor(from: number, to: number): Unit {
  const days = (to - from) / DAY_MS;
  return days <= 2 ? 'hour' : days <= 31 ? 'day' : days <= 7 * 31 ? 'week' : 'month';
}

/** The start of the column a moment falls in. Weeks start on Monday. */
export function columnStart(at: number, unit: Unit, offset: number): number {
  if (unit === 'hour') return slotStart(at, HOUR_MS, offset);
  const day = slotStart(at, DAY_MS, offset);
  const date = new Date(day + offset);
  if (unit === 'week') return day - ((date.getUTCDay() + 6) % 7) * DAY_MS;
  if (unit === 'month') return day - (date.getUTCDate() - 1) * DAY_MS;
  return day;
}

/** Every column in the period, including the empty ones. */
export function columns(
  accounts: AccountUsage[],
  from: number,
  to: number,
  unit: Unit,
  offset = 0
): Column[] {
  const slots = new Map<number, Column>();
  // The widest a column can be, so that a step from its start always lands in the next one.
  const step = { hour: HOUR_MS, day: DAY_MS, week: 7 * DAY_MS, month: 31 * DAY_MS }[unit];
  for (
    let at = columnStart(from, unit, offset);
    at <= to;
    at = columnStart(at + step, unit, offset)
  ) {
    slots.set(at, { at, models: [], cost: 0, tokens: 0 });
  }
  for (const point of accounts.flatMap((a) => a.series)) {
    const slot = slots.get(columnStart(Date.parse(point.at), unit, offset));
    if (!slot) continue;
    for (const m of point.models) {
      const model = slot.models.find((x) => x.model === m.model);
      if (model) {
        model.cost += m.cost;
        model.tokens += m.tokens;
      } else slot.models.push({ ...m });
      slot.cost += m.cost;
      slot.tokens += m.tokens;
    }
  }
  return [...slots.values()];
}

export const OTHER = '';

/**
 * Folds models too small to see into one part, once there are too many to tell apart. The
 * models come back in stacking order: by provider, so each one is a block, then by cost.
 */
export function foldSmall(
  slots: Column[],
  providerOf: (model: string) => string = () => ''
): { slots: Column[]; models: string[] } {
  const costs = new Map<string, number>();
  for (const m of slots.flatMap((s) => s.models))
    costs.set(m.model, (costs.get(m.model) ?? 0) + m.cost);
  const total = [...costs.values()].reduce((sum, cost) => sum + cost, 0);
  const ranked = [...costs]
    .sort((a, b) => providerOf(a[0]).localeCompare(providerOf(b[0])) || b[1] - a[1])
    .map(([model]) => model);
  const small = new Set(
    ranked.length > 4 ? ranked.filter((m) => (costs.get(m) ?? 0) < total * 0.06) : []
  );
  if (!small.size) return { slots, models: ranked };
  return {
    models: [...ranked.filter((m) => !small.has(m)), OTHER],
    slots: slots.map((s) => {
      const rest = s.models.filter((m) => small.has(m.model));
      const other = rest.reduce(
        (sum, m) => ({ ...sum, cost: sum.cost + m.cost, tokens: sum.tokens + m.tokens }),
        { model: OTHER, cost: 0, tokens: 0 }
      );
      return { ...s, models: [...s.models.filter((m) => !small.has(m.model)), other] };
    }),
  };
}

/** A round axis maximum just above the largest value. */
export function niceMax(value: number): number {
  if (value <= 0) return 1;
  const unit = 10 ** Math.floor(Math.log10(value));
  return ([1, 1.5, 2, 3, 4, 5, 6, 8, 10].find((n) => n * unit >= value) ?? 10) * unit;
}
