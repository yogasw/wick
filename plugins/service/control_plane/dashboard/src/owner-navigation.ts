const routes = new Set(['overview', 'devices', 'devices/pair', 'devices/mapping', 'storage', 'security', 'audit', 'workers']);

export function routeFromHash(hash: unknown): string {
  const path = typeof hash === 'string' && hash.startsWith('#') ? hash.slice(1) : '';
  if (path === 'home') return 'overview';
  return routes.has(path) ? path : 'overview';
}
