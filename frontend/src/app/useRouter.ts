import { useCallback, useState } from 'react';
import { pageSessionStorage } from '../shared/reloadDraft';
import {
  allowedRoute, routeSection, sectionRoute, storedRoute, storeRoute,
  type MainSection, type Route, type RouteStorage,
} from './router';

/**
 * Keeps the requested route and shows the one the person may see. The
 * requested route survives until the role is known, so an operator who asked
 * for the logs before the server answered still gets them. It also survives
 * loading the page again in the same tab, which an expired sign-in does.
 */
export function useRouter(operator = false, storage: RouteStorage | null = pageSessionStorage()) {
  const [requested, setRequested] = useState<Route>(() => storedRoute(storage));
  const route = allowedRoute(requested, operator);
  const navigate = useCallback((next: Route) => {
    storeRoute(storage, next);
    setRequested(next);
  }, [storage]);

  return {
    route,
    activeSection: routeSection(route),
    navigate,
    navigateSection: useCallback((section: MainSection) => navigate(sectionRoute(section)), [navigate]),
    openSettings: useCallback(() => navigate({ name: 'settings' }), [navigate]),
  };
}
