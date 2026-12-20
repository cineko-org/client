import { useEffect, useRef } from 'react';
import { initialMonitorForm } from '../features/monitors/model';
import type { useMonitors } from '../features/monitors/useMonitors';
import { presetDraftTemplate, type PresetDraft } from '../features/presets/model';
import type { usePresets } from '../features/presets/usePresets';
import { draftMatching, takeReloadDraft, useReloadDraft } from '../shared/reloadDraft';
import { MonitorEditorPage } from './pages/MonitorEditorPage';
import { PresetEditorPage } from './pages/PresetEditorPage';
import { useEditorRouteInitialization } from './useEditorRouteInitialization';

// An expired sign-in loads the page again. The editors keep what they hold
// in the tab and take it back once their route is open again.

export interface MonitorEditorRouteProps {
	monitorId: string | null;
	movies: Parameters<typeof MonitorEditorPage>[0]['movies'];
	presets: Parameters<typeof MonitorEditorPage>[0]['presets'];
	controller: ReturnType<typeof useMonitors>;
	onBack: () => void;
}

export function MonitorEditorRoute({ monitorId, controller, ...props }: MonitorEditorRouteProps) {
	const { edit, newMonitor, setForm, form } = controller;
	const draftKey = `monitor:${monitorId ?? 'new'}`;
	const restoreDraft = (id: string) => {
		const draft = draftMatching(initialMonitorForm, takeReloadDraft(draftKey));
		if (draft && draft.id === id) setForm(draft);
	};
	const loadItem = (id: string) => {
		if (!edit(id)) return false;
		restoreDraft(id);
		return true;
	};
	const startNew = () => {
		newMonitor();
		restoreDraft('');
	};
	useEditorRouteInitialization(monitorId, loadItem, startNew);
	const ready = !monitorId || form.id === monitorId;
	useReloadDraft(draftKey, () => (ready ? form : undefined));
	if (!ready) return null;
	return <MonitorEditorPage {...props} controller={controller} />;
}

export interface PresetEditorRouteProps {
	presetId: string | null;
	catalog: Parameters<typeof PresetEditorPage>[0]['catalog'];
	controller: ReturnType<typeof usePresets>;
	onBack: () => void;
	onRefreshCatalog: () => void;
}

export function PresetEditorRoute({ presetId, controller, ...props }: PresetEditorRouteProps) {
	const { edit, newPreset, restore, form } = controller;
	const draftKey = `preset:${presetId ?? 'new'}`;
	// The theater and auditorium of a draft load once the catalog is there.
	const pendingDraft = useRef<PresetDraft | null>(null);
	const takeDraft = (id: string) => {
		const draft = draftMatching(presetDraftTemplate, takeReloadDraft(draftKey));
		if (draft && draft.form.id === id) pendingDraft.current = draft;
	};
	const loadItem = (id: string) => {
		if (!edit(id)) return false;
		takeDraft(id);
		return true;
	};
	const startNew = () => {
		newPreset();
		takeDraft('');
	};
	useEditorRouteInitialization(presetId, loadItem, startNew);
	const catalogLoaded = props.catalog.theaters.length > 0;
	useEffect(() => {
		if (!catalogLoaded || !pendingDraft.current) return;
		restore(pendingDraft.current);
		pendingDraft.current = null;
	}, [catalogLoaded, restore]);
	const ready = !presetId || form.id === presetId;
	// A draft still waiting for the catalog is what the editor holds.
	useReloadDraft(draftKey, () => pendingDraft.current ?? (ready ? {
		form, region: controller.region, theaterId: controller.activeTheaterId,
		auditoriumId: controller.auditoriumId, pickedSeats: controller.pickedSeats,
	} satisfies PresetDraft : undefined));
	if (!ready) return null;
	return <PresetEditorPage {...props} controller={controller} />;
}
