import { describe, expect, it } from 'vitest';
import { act, renderHook } from '@testing-library/react';
import { allowedRoute, routeSection, sectionAllowed, sectionRoute, type Route } from '../src/app/router';
import { useRouter } from '../src/app/useRouter';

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
});
