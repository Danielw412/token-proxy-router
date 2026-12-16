import { describe, expect, test } from 'bun:test';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { MemoryRouter } from 'react-router-dom';
import '@/i18n';
import { SectionHeader } from '@/components/tpr/SectionHeader';
import { sections, sidebarPath } from '@/components/tpr/sections';

describe('sidebar destinations', () => {
  for (const section of Object.keys(sections) as Array<keyof typeof sections>) {
    test(section + ' keeps the sidebar selection and highlights only the current view', () => {
      for (const { to } of sections[section]) {
        const html = renderToStaticMarkup(
          createElement(
            MemoryRouter,
            { initialEntries: [to] },
            createElement(SectionHeader, { section })
          )
        );
        expect(sidebarPath(to.split('?')[0])).toBe(sections[section][0].to);
        expect(html.match(/aria-current="page"/g)).toHaveLength(1);
        expect(html).toContain('aria-current="page" href="' + to + '"');
      }
    });
  }

  test('a direct link into the configuration editor can return to General', () => {
    const html = renderToStaticMarkup(
      createElement(
        MemoryRouter,
        { initialEntries: ['/settings?field=port'] },
        createElement(SectionHeader, { section: 'settings' })
      )
    );
    expect(html).toContain('aria-current="page" href="/settings?view=advanced"');
    expect(html).toContain('href="/settings"');
  });

  test('preserves existing aliases, account editors and plugin paths', () => {
    expect(sidebarPath('/dashboard/')).toBe('/');
    expect(sidebarPath('/auth-files/oauth-model-alias')).toBe('/accounts');
    expect(sidebarPath('/ai-providers')).toBe('/accounts');
    expect(sidebarPath('/plugin-pages/example/1')).toBe('/plugin-pages/example/1');
  });
});
