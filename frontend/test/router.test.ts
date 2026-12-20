import { beforeEach, describe, expect, it } from 'vitest';
import { act, renderHook } from '@testing-library/react';
import {
  allowedRoute, parseRoute, routeSection, sectionAllowed, sectionRoute, storedRoute, storeRoute,
  type Route, type RouteStorage,
} from '../src/app/router';
import { useRouter } from '../src/app/useRouter';

beforeEach(() => sessionStorage.clear());

function memoryStorage(): RouteStorage & { values: Map<string, string> } {
  const values = new Map<string, string>();
  return { values, getItem: (key) => values.get(key) ?? null, setItem: (key, value) => { values.set(key, value); } };
}

const refusingStorage: RouteStorage = {
  getItem: () => { throw new DOMException('denied', 'SecurityError'); },
  setItem: () => { throw new DOMException('full', 'QuotaExceededError'); },
};

describe('application routes', () => {
  it.each<[Route, string | null]>([
    [{ name: 'home' }, 'home'],
    [{ name: 'monitors' }, 'monitors'],
    [{ name: 'monitor-detail', monitorId: 'monitor' }, 'monitors'],
    [{ name: 'monitor-new' }, 'monitors'],
    [{ name: 'monitor-edit', monitorId: 'monitor' }, 'monitors'],
    [{ name: 'presets' }, 'presets'],
    [{ name: 'preset-new' }, 'presets'],
    [{ name: 'preset-edit', presetId: 'preset' }, 'presets'],
		[{ name: 'operations' }, 'operations'],
		[{ name: 'openings' }, 'openings'],
    [{ name: 'settings' }, null],
  ])('maps $name to its main section', (route, section) => {
    expect(routeSection(route)).toBe(section);
  });

  it('creates root routes from main navigation sections', () => {
    expect(sectionRoute('home')).toEqual({ name: 'home' });
    expect(sectionRoute('monitors')).toEqual({ name: 'monitors' });
    expect(sectionRoute('presets')).toEqual({ name: 'presets' });
		expect(sectionRoute('operations')).toEqual({ name: 'operations' });
  });

  it('keeps operator-only sections from people who are not operators', () => {
    expect(sectionAllowed('operations', false)).toBe(false);
    expect(sectionAllowed('operations', true)).toBe(true);
    expect(sectionAllowed('openings', false)).toBe(true);
    expect(allowedRoute({ name: 'operations' }, false)).toEqual({ name: 'home' });
    expect(allowedRoute({ name: 'operations' }, true)).toEqual({ name: 'operations' });
    expect(allowedRoute({ name: 'settings' }, false)).toEqual({ name: 'settings' });
    expect(allowedRoute({ name: 'monitors' }, false)).toEqual({ name: 'monitors' });
  });

  it('shows home for the logs until the person is known to be an operator', () => {
    const { result, rerender } = renderHook(({ operator }) => useRouter(operator), { initialProps: { operator: false } });
    act(() => result.current.navigateSection('operations'));
    expect(result.current.route).toEqual({ name: 'home' });
    expect(result.current.activeSection).toBe('home');
    rerender({ operator: true });
    expect(result.current.route).toEqual({ name: 'operations' });
    expect(result.current.activeSection).toBe('operations');
  });

  it('owns typed route navigation and dedicated settings navigation', () => {
    const { result } = renderHook(() => useRouter());
    expect(result.current.route).toEqual({ name: 'home' });
    act(() => result.current.navigate({ name: 'monitor-detail', monitorId: 'monitor' }));
    expect(result.current.activeSection).toBe('monitors');
    act(() => result.current.navigateSection('presets'));
    expect(result.current.route).toEqual({ name: 'presets' });
    act(() => result.current.openSettings());
    expect(result.current.route).toEqual({ name: 'settings' });
  });

  it.each<Route>([
    { name: 'home' },
    { name: 'monitor-detail', monitorId: 'monitor' },
    { name: 'monitor-edit', monitorId: 'monitor' },
    { name: 'preset-edit', presetId: 'preset' },
    { name: 'operations' },
    { name: 'settings' },
  ])('reads back the kept route $name', (route) => {
    expect(parseRoute(JSON.stringify(route))).toEqual(route);
  });

  it.each([
    null, '', 'not json', 'null', '7', '"home"', '{}', '{"name":7}', '{"name":"toString"}', '{"name":"unknown"}',
    '{"name":"monitor-edit"}', '{"name":"monitor-edit","monitorId":""}', '{"name":"preset-edit","presetId":7}',
  ])('rejects %j as a kept route', (text) => {
    expect(parseRoute(text)).toBeNull();
  });

  it('keeps only the fields of a route', () => {
    expect(parseRoute('{"name":"monitors","monitorId":"x","extra":true}')).toEqual({ name: 'monitors' });
  });

  it('stores routes and falls back to home without a usable storage', () => {
    const storage = memoryStorage();
    expect(storedRoute(storage)).toEqual({ name: 'home' });
    storeRoute(storage, { name: 'preset-edit', presetId: 'preset' });
    expect(storedRoute(storage)).toEqual({ name: 'preset-edit', presetId: 'preset' });
    storage.values.set('cineko.route', 'broken');
    expect(storedRoute(storage)).toEqual({ name: 'home' });
    expect(storedRoute(null)).toEqual({ name: 'home' });
    expect(storedRoute(refusingStorage)).toEqual({ name: 'home' });
    expect(() => storeRoute(refusingStorage, { name: 'home' })).not.toThrow();
    expect(() => storeRoute(null, { name: 'home' })).not.toThrow();
  });

  it('comes back to the same route when the page loads again in the tab', () => {
    const storage = memoryStorage();
    const first = renderHook(() => useRouter(true, storage));
    act(() => first.result.current.navigate({ name: 'monitor-edit', monitorId: 'monitor' }));
    first.unmount();
    const reloaded = renderHook(() => useRouter(true, storage));
    expect(reloaded.result.current.route).toEqual({ name: 'monitor-edit', monitorId: 'monitor' });
    expect(reloaded.result.current.activeSection).toBe('monitors');
  });

  it('keeps the route in the tab session storage by default', () => {
    const first = renderHook(() => useRouter());
    act(() => first.result.current.openSettings());
    first.unmount();
    expect(renderHook(() => useRouter()).result.current.route).toEqual({ name: 'settings' });
  });

  it('restores a kept operator route only once the person is known to be an operator', () => {
    const storage = memoryStorage();
    storeRoute(storage, { name: 'operations' });
    const { result, rerender } = renderHook(({ operator }) => useRouter(operator, storage), { initialProps: { operator: false } });
    expect(result.current.route).toEqual({ name: 'home' });
    rerender({ operator: true });
    expect(result.current.route).toEqual({ name: 'operations' });
  });
});
