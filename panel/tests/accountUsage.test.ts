import { describe, expect, test } from 'bun:test';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router-dom';
import { usageAccounts } from '../dev/fixtures';
import { AccountUsageView } from '@/features/usage/AccountUsagePage';
import {
  byUrgency,
  firstToRunOut,
  columnStart,
  columns,
  foldSmall,
  mergeWorkloads,
  modelName,
  modelTones,
  niceMax,
  periodValue,
  predictLeft,
  relief,
  slotStart,
  unitFor,
} from '@/features/usage/accountUsageModel';
import {
  formatAround,
  formatMultiple,
  formatUsd,
  roughDuration,
  roundEstimate,
} from '@/features/usage/usageFormat';
import { normalizeAccountUsage } from '@/services/api/tpr';
import i18n from '@/i18n';

const DAY = 86_400_000;
const to = Date.UTC(2026, 11, 26, 12);
const from = Date.UTC(2026, 11, 20);
const report = normalizeAccountUsage(usageAccounts(from, to, false));

describe('account usage', () => {
  test('names models the way people do and leaves unknown IDs alone', () => {
    expect(modelName('claude-opus-5-6')).toBe('Opus 5.6');
    expect(modelName('claude-sonnet-5')).toBe('Sonnet 5');
    expect(modelName('claude-haiku-4-5-20251001')).toBe('Haiku 4.5');
    expect(modelName('gpt-6.3-astra')).toBe('GPT-6.3 Astra');
    expect(modelName('gpt-5.5')).toBe('GPT-5.5');
    expect(modelName('my-model')).toBe('my-model');
  });

  test('puts the limit that runs out first and finds an account with room', () => {
    const order = byUrgency(report.accounts);
    expect(order[0].id).toBe('claude-bob');
    const first = firstToRunOut(report.accounts)!;
    expect([first.account.id, first.window]).toEqual(['claude-bob', 'weekly']);
    const help = relief(report.accounts, first.account, 'weekly');
    expect(help?.target.id).toBe('claude-alice');
    // Bob burns 0.72% an hour of a $1,350 window, and Alice leaves part of $2,700 unused.
    const w = first.account.weekly!;
    const hours = (Date.parse(w.resetAt!) - Date.parse(w.emptyAt!)) / 3_600_000;
    expect(help?.value).toBeCloseTo(hours * 0.72 * 13.5, 0);
    expect(help?.enough).toBe(true);
    expect(relief([first.account], first.account, 'weekly')).toBeNull();
  });

  const level = { model: 'm', effort: 'high', tier: '' };
  const limit = (remaining: number | null, cost: number | null = null, burn = 0) => ({
    burn_per_hour: burn,
    remaining_percent: remaining,
    remaining_cost_usd: cost,
  });
  const predict = (
    account: object,
    benchmarks: object[],
    window: 'session' | 'weekly' = 'session'
  ) => {
    const data = normalizeAccountUsage({
      accounts: [
        {
          provider: 'claude',
          plan: 'max5',
          id: 'a',
          number: 1,
          usable: true,
          workloads: [{ ...level, requests: 100, cost_usd: 10 }],
          ...account,
        },
      ],
      benchmarks: benchmarks.map((b) => ({ provider: 'claude', plan: 'max5', ...level, ...b })),
    });
    return predictLeft(data.accounts, data.benchmarks, window, to)[0];
  };

  test('predicts what is left from the quota the same level used before', () => {
    const past = [
      { window: 'session', requests_per_window: 1000 },
      { window: 'weekly', requests_per_window: 8000 },
    ];
    // 40% of 1,000 is less than 90% of 8,000. At 20% an hour that is gone in two hours.
    const [row] = predict({ session: limit(40, null, 20), weekly: limit(90) }, past).models[0].rows;
    expect([row.requests, row.lasts, row.past]).toEqual([400, 2, 100]);
    // Nothing running and no history to go by: no guess.
    const idle = predict({ session: limit(40), weekly: limit(90) }, past);
    expect([idle.main?.lasts, idle.usual]).toEqual([null, true]);
    // With history, the usual pace: 20 requests in each of the 4 hours that saw work.
    const worked = [5, 30, 31, 60].map((hours) => ({
      at: new Date(to - hours * 3_600_000).toISOString(),
      models: [{ model: 'm', cost_usd: 2 }],
    }));
    const usual = predict({ session: limit(40), weekly: limit(90), series: worked }, past);
    expect(usual.main?.lasts).toBeCloseTo(400 / 20, 6);
    // A week also has nights, so there the same work spreads over all 60 hours.
    const week = predict({ weekly: limit(50), series: worked }, past, 'weekly');
    expect(week.main?.lasts).toBeCloseTo(4000 / (80 / 60), 0);
    // A level that costs half the quota lasts twice as long at the same number of requests.
    const light = { ...level, effort: 'low', requests: 50, cost_usd: 2 };
    const heavy = { ...level, requests: 100, cost_usd: 10 };
    const both = predict({ session: limit(40, null, 20), workloads: [heavy, light] }, [
      ...past,
      { ...past[0], effort: 'low', requests_per_window: 2000 },
    ]);
    expect(both.models[0].rows.map((r) => [r.effort, r.lasts])).toEqual([
      ['low', 4],
      ['high', 2],
    ]);
    // The same balance in money and tokens: 400 more like the 100 that cost $10 and 5M tokens.
    const [priced] = predict(
      {
        weekly: limit(5),
        workloads: [{ ...level, requests: 100, cost_usd: 10, total_tokens: 5e6 }],
      },
      past
    ).models[0].rows;
    expect([priced.requests, priced.value, priced.tokens]).toEqual([400, 40, 2e7]);
    const unpriced = { ...level, requests: 100, total_tokens: 5e6, unpriced_tokens: 5e6 };
    const free = predict({ weekly: limit(5), workloads: [unpriced] }, past).main;
    expect([free?.value, free?.tokens]).toEqual([null, 2e7]);
    // A nearly spent week is the real limit, even with a fresh 5-hour window.
    const spent = predict({ session: limit(100), weekly: limit(2) }, past).main;
    expect([spent?.requests, spent?.parts[0].limit]).toEqual([160, 'weekly']);
    // Without a 5-hour limit only the week counts.
    expect(predict({ weekly: limit(50) }, past).main?.requests).toBe(4000);
    expect(predict({ session: limit(40), weekly: limit(90) }, past, 'weekly').main?.requests).toBe(
      7200
    );
  });

  test('falls back to the API price of a level and never guesses beyond that', () => {
    // $5 left at 10 cents a request.
    expect(predict({ weekly: limit(50, 5) }, []).main?.requests).toBe(50);
    const unknown = predict({ weekly: limit(50) }, []);
    expect([unknown.models.length, unknown.unknown.length]).toEqual([0, 1]);
    expect(predict({ weekly: limit(null) }, []).unknown).toHaveLength(1);
    expect(predict({ session: limit(40), weekly: limit(90, 5) }, []).unknown).toHaveLength(1);
    // Too few requests to learn from.
    const few = [{ ...level, requests: 5, cost_usd: 1 }];
    expect(predict({ weekly: limit(50, 5), workloads: few }, []).models).toEqual([]);
  });

  test('counts only accounts that can take work, and the reset that really helps', () => {
    const data = structuredClone(report.accounts);
    data[0].usable = false;
    const [off] = predictLeft(data, report.benchmarks, 'session', to);
    expect(off.accounts.map((a) => a.id)).toEqual(['claude-bob']);
    expect(off.off.map((a) => a.id)).toEqual(['claude-alice']);
    // Removed: still learned from, but neither counted nor listed.
    Object.assign(data[0], { number: 0, session: null, weekly: null });
    const [removed] = predictLeft(data, report.benchmarks, 'session', to);
    expect([removed.accounts.length, removed.unknown.length, removed.off.length]).toEqual([
      1, 0, 0,
    ]);
    expect(removed.main?.past).toBe(off.main!.past);
    // Alice's week is nearly gone, so her new 5-hour window brings nothing. Bob's does.
    const week = structuredClone(report.accounts);
    week[0].weekly!.remaining = 1;
    const [held] = predictLeft(week, report.benchmarks, 'session', to);
    expect([held.next?.account.id, held.next?.limit]).toEqual(['claude-bob', 'session']);
  });

  test('leaves out the quota the user reserved', () => {
    const left = (reserved: number) => {
      const data = structuredClone(report.accounts).filter((a) => a.id === 'claude-alice');
      data[0].session!.reserved = reserved;
      return predictLeft(data, report.benchmarks, 'session', to)[0].main!;
    };
    const { remaining } = report.accounts.find((a) => a.id === 'claude-alice')!.session!;
    expect(left(remaining! / 2).requests).toBeCloseTo(left(0).requests / 2);
    expect(left(remaining! / 2).lasts!).toBeCloseTo(left(0).lasts! / 2);
    expect(left(100).requests).toBe(0);
  });

  test('adds up accounts and lists the levels of the models used most', () => {
    const [claude, codex] = predictLeft(report.accounts, report.benchmarks, 'session', to);
    expect(claude.models[0].model).toBe('claude-opus-5-6');
    expect(claude.models[0].rows.map((r) => r.effort)).toEqual(['medium', 'high', 'xhigh']);
    expect(claude.main?.effort).toBe('high');
    expect(claude.main?.parts.map((p) => p.account.id)).toEqual(['claude-alice', 'claude-bob']);
    expect(claude.main?.requests).toBe(claude.main!.parts.reduce((sum, p) => sum + p.requests, 0));
    expect(codex.unknown.map((a) => a.id)).toEqual(['codex-grace']);
    expect([claude.weekOnly, codex.weekOnly]).toEqual([false, true]);
    // New quota comes with the first reset, not the last one.
    expect(claude.next?.account.id).toBe('claude-alice');
    const hours = (claude.next!.at - to) / 3_600_000;
    const fable = claude.models.find((m) => m.model === 'claude-fable-5-2')!.rows[0];
    expect([claude.usual, claude.main!.lasts! > hours, fable.lasts! < hours]).toEqual([
      false,
      true,
      true,
    ]);
  });

  test('missing figures stay missing instead of becoming zero', () => {
    const [account] = normalizeAccountUsage({
      accounts: [{ provider: 'codex', weekly: { remaining_percent: null } }],
    }).accounts;
    expect(account.session).toBeNull();
    expect(account.planPrice).toBeNull();
    expect(account.weekly?.remaining).toBeNull();
    expect(account.weekly?.remainingCost).toBeNull();
    expect(periodValue([], from, to)).toBeNull();
  });

  test('compares usage only with the days that were tracked', () => {
    const [account] = normalizeAccountUsage({
      accounts: [
        {
          plan_price_usd: 365,
          cost_usd: 240,
          series: [{ at: new Date(to - 2 * DAY).toISOString() }],
        },
      ],
    }).accounts;
    // Two days of a $365 plan cost $24.
    expect(periodValue([account], to - 90 * DAY, to)?.price).toBeCloseTo(24, 6);
    expect(periodValue([account], to - 90 * DAY, to)?.multiple).toBeCloseTo(10, 6);
  });

  test('the chart, ledger and totals agree', () => {
    const total = report.accounts.reduce((sum, a) => sum + a.cost, 0);
    const days = columns(report.accounts, from, to, 'day');
    expect(days).toHaveLength(7);
    expect(days.reduce((sum, d) => sum + d.cost, 0)).toBeCloseTo(total, 1);
    expect(mergeWorkloads(report.accounts).reduce((sum, w) => sum + w.cost, 0)).toBeCloseTo(
      total,
      1
    );
    for (const a of report.accounts) expect(a.input + a.read + a.created + a.output).toBe(a.total);
  });

  test('days start at the reader\u2019s midnight and small models fold without losing cost', () => {
    const at = Date.UTC(2026, 11, 26, 3, 30);
    expect(slotStart(at, DAY, 0)).toBe(Date.UTC(2026, 11, 26));
    expect(slotStart(at, DAY, -5 * 3_600_000)).toBe(Date.UTC(2026, 11, 25, 5));
    const local = -5 * 3_600_000;
    const shifted = normalizeAccountUsage(usageAccounts(from - local, to, false, false, local));
    const days = columns(shifted.accounts, from - local, to, 'day', local);
    const cost = shifted.accounts.reduce((sum, a) => sum + a.cost, 0);
    expect(days.reduce((sum, d) => sum + d.cost, 0)).toBeCloseTo(cost, 1);
    const folded = foldSmall(days);
    expect(folded.models.at(-1)).toBe('');
    expect(folded.models).not.toContain('gpt-6.1-terra');
    expect(folded.slots.flatMap((s) => s.models).reduce((sum, m) => sum + m.cost, 0)).toBeCloseTo(
      cost,
      1
    );
  });

  test('columns get wider with the period, and none is lost or counted twice', () => {
    expect([1, 7, 30, 200, 900].map((days) => unitFor(to - days * DAY, to))).toEqual([
      'hour',
      'day',
      'day',
      'week',
      'month',
    ]);
    const start = (unit: 'week' | 'month') =>
      new Date(columnStart(to, unit, 0)).toISOString().slice(0, 10);
    expect([start('week'), start('month')]).toEqual(['2026-12-21', '2026-12-01']);
    const long = normalizeAccountUsage(usageAccounts(to - 800 * DAY, to, false)).accounts;
    const cost = long.reduce((sum, a) => sum + a.cost, 0);
    for (const unit of ['day', 'week', 'month'] as const) {
      const all = columns(long, to - 800 * DAY, to, unit);
      expect(new Set(all.map((c) => c.at)).size).toBe(all.length);
      expect(all.reduce((sum, c) => sum + c.cost, 0) / cost).toBeCloseTo(1, 4);
    }
    expect(columns(long, to - 800 * DAY, to, 'month')).toHaveLength(27);
  });

  test('merging accounts does not change the source rows, and a filter keeps colours', () => {
    const before = report.accounts[0].workloads[0].cost;
    mergeWorkloads([report.accounts[0], report.accounts[0]]);
    expect(report.accounts[0].workloads[0].cost).toBe(before);
    const tones = modelTones(report.accounts);
    expect(new Set(tones.values()).size).toBe(tones.size);
  });

  test('formats money, multiples and axis limits', () => {
    expect([formatUsd(1284.4, 'en'), formatUsd(8.716, 'en'), formatUsd(0.0561, 'en')]).toEqual([
      '$1,284',
      '$8.72',
      '$0.056',
    ]);
    const at = new Date(2026, 11, 26, 12).getTime();
    expect(formatAround(at + 3.27 * 3_600_000, at, 'en')).toMatch(/^3:20\sPM$/);
    expect(formatAround(at + 30.6 * 3_600_000, at, 'en')).toMatch(/^Sunday,? 7\sPM$/);
    expect([roughDuration(47 * 60_000), roughDuration(11.4 * 3_600_000)]).toEqual(['50m', '11h']);
    expect([formatMultiple(58.6), formatMultiple(9.31)]).toEqual(['59x', '9.3x']);
    expect([53574, 1280, 297.4, 8.2, 0].map((n) => roundEstimate(n))).toEqual([
      54000, 1300, 300, 8, 0,
    ]);
    expect(roundEstimate(11889, 3)).toBe(11900);
    expect([niceMax(609), niceMax(0), niceMax(1000), niceMax(10.1)]).toEqual([800, 1, 1000, 15]);
  });

  test('renders every state without a figure it cannot back up', async () => {
    await i18n.changeLanguage('en');
    const loaded = { report, range: '7' as const, from, to, offset: 0 };
    const render = (data = report, measure: 'time' | 'money' | 'tokens' = 'time') =>
      renderToStaticMarkup(
        createElement(
          MemoryRouter,
          null,
          createElement(AccountUsageView, {
            now: { ...loaded, report: data },
            past: loaded,
            window: 'session',
            measure,
            onMeasure: () => {},
          })
        )
      );
    const page = render();
    expect(page).toContain('of Opus 5.6 high left');
    expect(page).toContain('Claude 2 hits its weekly limit around');
    expect(page).toContain('Not counted yet, too few readings: Codex 2');
    expect(page).toContain('Enough at your current pace: Codex 1 gets a new weekly window');
    expect(page).toContain('Details');
    const change = (edit: (data: typeof report) => void) => {
      const data = structuredClone(report);
      for (const a of data.accounts) {
        for (const w of [a.session, a.weekly]) if (w) w.emptyAt = null;
      }
      edit(data);
      return render(data);
    };
    const money = render(report, 'money');
    expect(money).toMatch(/<strong>\$\d+<\/strong>/);
    expect(money).toContain('of Opus 5.6 high left, at API prices');
    const tokens = render(report, 'tokens');
    expect(tokens).toMatch(/<strong>\d+M<\/strong>/);
    expect(tokens).toContain('tokens since Dec 20, cached ones included');
    // Longer than a whole window is not counted out: there is new quota long before.
    expect(page).toContain('<strong>7d+</strong>');
    // An account that is nearly spent is named even when nothing uses it now.
    const spent = change((data) => {
      Object.assign(data.accounts[0].weekly!, { remaining: 5, projected: null });
    });
    expect(spent).toContain('Claude 1 is almost used up');
    // Nothing to warn about, no warning.
    expect(change(() => {})).not.toContain('Change route');
    const nothing = change((data) => {
      data.benchmarks = [];
      for (const a of data.accounts) {
        for (const w of [a.session, a.weekly]) if (w) w.remainingCost = null;
      }
    });
    expect(nothing).toContain('Not enough use yet to predict');
    for (const html of [page, money, tokens, spent, nothing]) {
      expect(html).not.toMatch(/NaN|Infinity|undefined|tpr\.account_usage/);
      expect(html).not.toMatch(/requests/i);
    }
  });
});
