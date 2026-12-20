import { useCallback, useState } from 'react';
import { allowedRoute, homeRoute, routeSection, sectionRoute, type MainSection, type Route } from './router';

/**
 * Keeps the requested route and shows the one the person may see. The
 * requested route survives until the role is known, so an operator who asked
 * for the logs before the server answered still gets them.
 */
export function useRouter(operator = false) {
  const [requested, setRoute] = useState<Route>(homeRoute);
  const route = allowedRoute(requested, operator);

  return {
    route,
    activeSection: routeSection(route),
    navigate: setRoute,
    navigateSection: useCallback((section: MainSection) => setRoute(sectionRoute(section)), []),
    openSettings: useCallback(() => setRoute({ name: 'settings' }), []),
  };
}
