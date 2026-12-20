export type Route =
  | { name: 'home' }
  | { name: 'monitors' }
  | { name: 'monitor-detail'; monitorId: string }
  | { name: 'monitor-new' }
  | { name: 'monitor-edit'; monitorId: string }
  | { name: 'presets' }
  | { name: 'preset-new' }
  | { name: 'preset-edit'; presetId: string }
	| { name: 'operations' }
  | { name: 'openings' }
  | { name: 'settings' };

export type MainSection = 'home' | 'monitors' | 'presets' | 'openings' | 'operations';

export const homeRoute: Route = { name: 'home' };

export function routeSection(route: Route): MainSection | null {
  switch (route.name) {
    case 'home':
      return 'home';
    case 'monitors':
    case 'monitor-detail':
    case 'monitor-new':
    case 'monitor-edit':
      return 'monitors';
    case 'presets':
    case 'preset-new':
    case 'preset-edit':
      return 'presets';
		case 'operations':
			return 'operations';
    case 'openings':
      return 'openings';
    case 'settings':
      return null;
  }
}

export function sectionRoute(section: MainSection): Route {
  return { name: section };
}

/** Sections only an operator sees: the logs reveal every person's bookings. */
const operatorSections: ReadonlySet<MainSection> = new Set(['operations']);

/** Whether a person with this role may open the section. */
export function sectionAllowed(section: MainSection, operator: boolean): boolean {
  return operator || !operatorSections.has(section);
}

/** The route a person with this role sees: an operator-only route shows home to others. */
export function allowedRoute(route: Route, operator: boolean): Route {
  const section = routeSection(route);
  return section === null || sectionAllowed(section, operator) ? route : homeRoute;
}

/** The id fields each route carries. */
const routeFields: ReadonlyMap<string, readonly string[]> = new Map([
  ['home', []],
  ['monitors', []],
  ['monitor-detail', ['monitorId']],
  ['monitor-new', []],
  ['monitor-edit', ['monitorId']],
  ['presets', []],
  ['preset-new', []],
  ['preset-edit', ['presetId']],
  ['operations', []],
  ['openings', []],
  ['settings', []],
]);

/** Reads a route written by JSON.stringify, or null when text is not one. */
export function parseRoute(text: string | null): Route | null {
  if (text === null) return null;
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    return null;
  }
  if (!value || typeof value !== 'object' || !('name' in value) || typeof value.name !== 'string') return null;
  const fields = routeFields.get(value.name);
  if (!fields) return null;
  const route: Record<string, string> = { name: value.name };
  for (const field of fields) {
    const id: unknown = (value as Record<string, unknown>)[field];
    if (typeof id !== 'string' || id === '') return null;
    route[field] = id;
  }
  return route as unknown as Route;
}

/** Where the page keeps its route; the tab's session storage. */
export interface RouteStorage {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

const routeStorageKey = 'cineko.route';

/**
 * The route the page showed before it was loaded again, such as by the
 * reload that signs in again after the session expired; home otherwise.
 */
export function storedRoute(storage: RouteStorage | null): Route {
  try {
    return parseRoute(storage?.getItem(routeStorageKey) ?? null) ?? homeRoute;
  } catch {
    return homeRoute;
  }
}

/** Keeps route for the next load of the page in this tab. */
export function storeRoute(storage: RouteStorage | null, route: Route): void {
  try {
    storage?.setItem(routeStorageKey, JSON.stringify(route));
  } catch {
    // The route is only lost when the page loads again.
  }
}
