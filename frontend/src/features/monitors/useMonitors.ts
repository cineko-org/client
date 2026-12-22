import { stateMonitors } from '../../api/resources';
import type { WebUIState } from '../../api/proto';
import type { Notify } from '../../components/core/feedback';
import { useMonitorCommands } from './useMonitorCommands';
import { useMonitorEditor, type ReadMonitorReadiness } from './useMonitorEditor';

export function useMonitors(
	state: WebUIState,
  userId: string,
	reload: () => Promise<WebUIState>,
  notify: Notify,
  onSaved: () => void,
  readReadiness?: ReadMonitorReadiness,
) {
  const editor = useMonitorEditor(state, userId, reload, notify, onSaved, readReadiness);
	const commands = useMonitorCommands(state, userId, reload, notify);
	return { monitors: stateMonitors(state), ...editor, ...commands };
}
