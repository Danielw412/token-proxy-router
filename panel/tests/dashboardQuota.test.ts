import { afterAll, beforeAll, describe, expect, test } from 'bun:test';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { quotaPools, routerPools } from '../dev/fixtures';
import i18n from '@/i18n';
import { PoolOverview } from '@/features/dashboard/PoolOverview';
import { DAY_MS, HOUR_MS } from '@/features/quota/chart/chartModel';
import {
  normalizePoolsResponse,
  normalizeRouterPool,
  type QuotaPool,
  type QuotaWindow,
  type RouterPool,
} from '@/services/api/tpr';

const now = Date.UTC(2026, 9, 26, 12);
const forecastFor = (window: QuotaWindow) =>
  normalizePoolsResponse(
    quotaPools(now, {
      from: now - 3 * (window === 'weekly' ? DAY_MS : HOUR_MS),
      to: now + (window === 'weekly' ? 7 * DAY_MS : 5 * HOUR_MS),
      window,
      burn: '3h',
      future: 'same',
    })
  );
const weekly = forecastFor('weekly');
const router = normalizeRouterPool(routerPools(now).pools[0]);
const render = (pool: QuotaPool, route?: RouterPool, window: QuotaWindow = 'weekly') =>
  renderToStaticMarkup(
    createElement(PoolOverview, {
      pool,
      router: route,
      now,
      window,
      forecast: window === 'weekly' ? { ...weekly, pools: [pool] } : forecastFor(window),
      loading: false,
      busy: false,
      act: async () => {},
    })
  );

const language = i18n.language;
beforeAll(async () => {
  await i18n.changeLanguage('en');
});
afterAll(async () => {
  await i18n.changeLanguage(language);
});

describe('dashboard priorities', () => {
  const [claude, codex] = weekly.pools;
  test('distinguishes an on-pace pool from one forecast to run out before reset', () => {
    expect(render(claude, router)).toContain('On pace through');
    expect(render(codex)).toContain('Empties in');
    expect(render({ ...claude, remainingPercent: 0 })).toContain('Weekly quota exhausted');
    expect(render({ ...claude, burnPerHour: 0 })).toContain('No recent usage');
  });

  test('unknown balances and sparse history never imply a safe forecast', () => {
    const empty = render({ ...claude, capacityPercent: 0, fiveHourCapacityPercent: 0 });
    expect(empty).toContain('Waiting for data');
    expect(empty).not.toContain('of 0%');
    expect(render({ ...claude, recorded: claude.recorded.slice(0, 1) })).toContain(
      'Waiting for more readings'
    );
  });

  test('switching the plot to 5 hours keeps both headline totals and uses hourly ticks', () => {
    const html = render(claude, router, 'session');
    expect(html).toContain('555%');
    expect(html).toContain(
      'Claude pool: ' + claude.fiveHourRemainingPercent + '% of 600% remaining'
    );
    expect(html).toContain('Next 5-hour reset in');
    expect(html).toMatch(/>\d+:00/);
  });

  test('uses the reported fallback, hides addresses, and shows the correct per-account minimum', () => {
    const html = render(claude, {
      ...router,
      mode: 'manual',
      pinned: router.accounts[0].id,
      routing: router.accounts[1].id,
      routingNote: 'Pinned account is unavailable',
      settings: {
        ...router.settings,
        account_limits: { [router.accounts[1].id]: { short: 10, long: 5 } },
      },
    });
    expect(html).toContain('Routed to<strong>Account 2</strong>');
    expect(html).toContain('Pinned account is unavailable');
    expect(html).not.toContain('@example.com');
    expect(html).toContain('Keep 10% in reserve');
    expect(html).toContain('Keep 5% in reserve');
    expect(html).toContain('Change route');
    expect(html).not.toContain('Use now');
    expect(html).not.toContain('type="number"');
  });

  test('strict rejection and disabled routing never mark a previous destination as in use', () => {
    const rejected = render(claude, {
      ...router,
      routing: '',
      routingNote: 'Requests are rejected',
    });
    expect(rejected).toContain('Requests are rejected');
    expect(rejected).not.toContain('aria-current="true"');
    const disabled = render(claude, { ...router, enabled: false });
    expect(disabled).toContain('Quota routing is off');
    expect(disabled).not.toContain('Change route');
  });

  test('quota windows remain readable when the routing resource is unavailable', () => {
    const html = render(claude);
    expect(html.match(/role="meter"/g)).toHaveLength(2 * claude.accounts.length);
    expect(html).not.toContain('Change route');
    expect(html).not.toContain('NaN');
  });
});
