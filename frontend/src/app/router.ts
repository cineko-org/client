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
