export const sections = {
  reports: [
    { to: '/quota', label: 'tpr.nav.history' },
    { to: '/account-usage', label: 'tpr.nav.account_usage' },
    { to: '/usage', label: 'tpr.nav.clients' },
    { to: '/traffic', label: 'tpr.nav.traffic' },
  ],
  connect: [
    { to: '/connect', label: 'tpr.nav.tools' },
    { to: '/quick-start', label: 'nav.quick_start' },
  ],
  settings: [
    { to: '/settings', label: 'tpr.nav.general' },
    { to: '/system', label: 'tpr.nav.system' },
    { to: '/settings?view=advanced', label: 'tpr.settings.view_advanced' },
  ],
};

export function sidebarPath(pathname: string) {
  const path = pathname.replace(/\/$/, '') || '/';
  if (path === '/dashboard') return '/';
  if (path === '/ai-providers' || path === '/auth-files' || path.startsWith('/auth-files/')) {
    return '/accounts';
  }
  for (const links of Object.values(sections)) {
    if (links.some(({ to }) => to === path)) return links[0].to;
  }
  return path;
}
