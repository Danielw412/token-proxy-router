import { afterAll, beforeAll, describe, expect, test } from 'bun:test';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { quotaPools } from '../dev/fixtures';
import i18n from '@/i18n';
import { PoolChart, type PoolChartProps } from '@/features/quota/chart/PoolChart';
import { DAY_MS, formatDayTick, startOfLocalDay } from '@/features/quota/chart/chartModel';
import { normalizePoolsResponse, type QuotaPool } from '@/services/api/tpr';

const NOW = Date.UTC(2026, 9, 26, 12);
// The dashboard shows three days of history and a week of forecast.
const FROM = NOW - 3 * DAY_MS;
const TO = NOW + 7 * DAY_MS;
const WIDTHS = [260, 320, 480, 560, 720];

const [claude, codex] = normalizePoolsResponse(
  quotaPools(NOW, { from: FROM, to: TO, burn: '3h', future: 'same' })
).pools;

const render = (pool: QuotaPool, extra: Partial<PoolChartProps> = {}) =>
  renderToStaticMarkup(
    createElement(PoolChart, {
      pool,
      title: pool.provider === 'claude' ? 'Claude' : 'Codex',
      color: 'red',
      now: NOW,
      from: FROM,
      to: TO,
      mode: 'remaining',
      burnHours: 3,
      futureMultiplier: 1,
      compact: true,
      ...extra,
    })
  );

const attrs = (tag: string) =>
  Object.fromEntries(
    Array.from(tag.matchAll(/([\w-]+)="([^"]*)"/g), (match) => [match[1], match[2]])
  );

const elements = (html: string, name: string) =>
  Array.from(html.matchAll(new RegExp(`<${name}\\b[^>]*>`, 'g')), (match) => attrs(match[0]));

const texts = (html: string) =>
  Array.from(html.matchAll(/<text\b([^>]*)>([^<]*)<\/text>/g), (match) => ({
    ...attrs(match[1]),
    content: match[2],
  }));

const svgSize = (html: string) => {
  const svg = elements(html, 'svg')[0];
  return { width: Number(svg.width), height: Number(svg.height) };
};

const dayLabels = (html: string) => {
  const { height } = svgSize(html);
  // Date labels sit on the bottom row, below the zero guide and its "0%".
  return texts(html)
    .filter((text) => Number(text.y) > height - 14)
    .map((text) => ({ x: Number(text.x), content: text.content }));
};

const verticalLines = (html: string) =>
  elements(html, 'line').filter((line) => line.x1 === line.x2);

let language = 'en';
beforeAll(async () => {
  language = i18n.language;
  await i18n.changeLanguage('en');
});
afterAll(async () => {
  await i18n.changeLanguage(language);
});

describe('compact pool chart', () => {
  test('is 166px tall at every dashboard width', () => {
    for (const width of [...WIDTHS, 960]) {
      const html = render(claude, { initialWidth: width });
      expect(svgSize(html)).toEqual({ width, height: 166 });
      expect(html).toContain(`viewBox="0 0 ${width} 166"`);
      expect(html).not.toContain('NaN');
    }
  });

  test('labels zero, half and the weighted capacity', () => {
    const percents = (html: string) =>
      texts(html)
        .map((text) => text.content)
        .filter((content) => /^\d+%$/.test(content));
    expect(percents(render(claude, { initialWidth: 320 }))).toEqual(['0%', '300%', '600%']);
    expect(percents(render(codex, { initialWidth: 320 }))).toEqual(['0%', '225%', '450%']);
  });

  test('draws horizontal guides and no day grid', () => {
    const html = render(claude, { initialWidth: 720 });
    const lines = elements(html, 'line');
    const horizontal = lines.filter((line) => line.y1 === line.y2);
    expect(horizontal).toHaveLength(3);
    // The only vertical line is the Now marker.
    expect(verticalLines(html)).toHaveLength(1);
    expect(
      verticalLines(render(claude, { compact: false, initialWidth: 720 })).length
    ).toBeGreaterThan(5);
  });

  test('day labels are local, sparse and never overlap or leave the chart', () => {
    const localDays = new Set<string>();
    for (let day = startOfLocalDay(FROM) - DAY_MS; day <= TO + DAY_MS; day += DAY_MS / 2) {
      localDays.add(formatDayTick(startOfLocalDay(day) + DAY_MS / 2, 'en'));
    }
    const counts = WIDTHS.map((width) => {
      const labels = dayLabels(render(claude, { initialWidth: width }));
      expect(labels.length).toBeGreaterThanOrEqual(2);
      labels.forEach((label, index) => {
        expect(localDays.has(label.content)).toBe(true);
        const half = (label.content.length * 6.5) / 2;
        expect(label.x - half).toBeGreaterThanOrEqual(0);
        expect(label.x + half).toBeLessThanOrEqual(width);
        const previous = labels[index - 1];
        if (previous) {
          const gap = label.x - half - (previous.x + (previous.content.length * 6.5) / 2);
          expect(gap).toBeGreaterThanOrEqual(8);
        }
      });
      return labels.length;
    });
    // Narrow charts thin their labels out; wide ones show more.
    expect(counts[0]).toBeLessThan(counts[counts.length - 1]);
    expect(counts[0]).toBeLessThanOrEqual(5);
  });

  test('fills recorded solidly and the forecast more lightly', () => {
    const html = render(claude, { initialWidth: 480 });
    const areas = elements(html, 'path').filter((path) => path['fill-opacity']);
    const opacities = areas.map((path) => Number(path['fill-opacity']));
    expect(areas.every((path) => path.fill === 'red')).toBe(true);
    expect(new Set(opacities).size).toBe(2);
    const [forecast, recorded] = [Math.min(...opacities), Math.max(...opacities)];
    expect(recorded).toBeGreaterThan(forecast * 2);
    expect(html).not.toContain('url(#');
    expect(html).not.toContain('<linearGradient');
    // Recorded and forecast lines are drawn on top of the fills.
    const lines = elements(html, 'path').filter((path) => !path.fill);
    expect(lines.length).toBeGreaterThanOrEqual(2);
  });

  test('marks Now with a line, a label and a dot on the current value', () => {
    const html = render(claude, { initialWidth: 320 });
    expect(html).toContain('>Now<');
    const [nowLine] = verticalLines(html);
    const dot = elements(html, 'circle').find((circle) => circle.r === '4');
    expect(dot?.cx).toBe(nowLine.x1);
    // The marker stops at the zero guide rather than running through the date row.
    const zero = Math.max(...elements(html, 'line').map((line) => Number(line.y1)));
    expect(Number(nowLine.y2)).toBe(zero);
  });

  test('hides reset and empty text but keeps the empty ring', () => {
    for (const width of WIDTHS) {
      const compact = render(codex, { initialWidth: width });
      expect(compact).not.toMatch(/>[+-]\d+%</);
      expect(compact).not.toMatch(/Empty \w+ \d+:\d+/);
      expect(elements(compact, 'circle').some((circle) => circle.r === '5')).toBe(true);
    }
    const full = render(codex, { compact: false, initialWidth: 720 });
    expect(full).toMatch(/>[+-]\d+%</);
    expect(full).toMatch(/Empty \w+ \d+:\d+/);
  });

  test('keeps keyboard reading and the accessible summary', () => {
    const html = render(claude, { initialWidth: 320 });
    expect(html).toContain('tabindex="0"');
    expect(html).toContain('role="group"');
    expect(html).toContain(
      `aria-label="${i18n.t('tpr.quota.chart_keyboard_hint', { pool: 'Claude' })}"`
    );
    expect(html).toContain('role="img"');
    expect(html).toContain('Claude pool: 555% of 600% remaining');
    expect(html).toContain('<figcaption');
  });

  test('explains missing history', () => {
    const recording = render(
      {
        ...claude,
        recorded: [],
        coverage: { firstSampleAt: new Date(NOW - 60_000).toISOString(), samples: 0 },
      },
      { initialWidth: 260 }
    );
    expect(recording).toContain('Recording started');
    expect(svgSize(recording).height).toBe(166);
    expect(elements(recording, 'circle').some((circle) => circle.r === '4')).toBe(false);
    expect(recording).not.toContain('NaN');

    const outOfRange = render({ ...claude, recorded: [] }, { initialWidth: 260 });
    expect(outOfRange).toContain('No readings in this date range.');
  });

  test('a lone reading still shows as a dot', () => {
    const at = new Date(NOW - 3_600_000).toISOString();
    const html = render(
      { ...claude, recorded: [{ at, percent: 500 }], coverage: { firstSampleAt: at, samples: 1 } },
      { initialWidth: 260 }
    );
    expect(elements(html, 'circle').some((circle) => circle.r === '3')).toBe(true);
    expect(html).not.toContain('NaN');
  });
});

describe('default chart', () => {
  test('compact={false} matches leaving the prop out', () => {
    for (const pool of [claude, codex]) {
      for (const width of [320, 960]) {
        expect(render(pool, { compact: false, initialWidth: width })).toBe(
          render(pool, { compact: undefined, initialWidth: width })
        );
      }
    }
  });

  test('keeps its own heights, gradient and labels', () => {
    const wide = render(claude, { compact: undefined, initialWidth: 960 });
    expect(svgSize(wide).height).toBe(300);
    expect(wide).toContain('<linearGradient');
    expect(wide).toMatch(/>[+-]\d+%</);
    expect(svgSize(render(claude, { compact: undefined, initialWidth: 320 })).height).toBe(232);
  });
});
