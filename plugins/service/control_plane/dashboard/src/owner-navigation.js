const routes = new Set(['overview', 'devices', 'devices/pair', 'storage', 'security', 'audit']);

export function routeFromHash(hash) {
  const path = typeof hash === 'string' && hash.startsWith('#') ? hash.slice(1) : '';
  return routes.has(path) ? path : 'overview';
}
