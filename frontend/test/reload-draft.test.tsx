import { create } from '@bufbuild/protobuf';
import { act, cleanup, render, renderHook, screen, waitFor } from '@testing-library/react';
import { useState } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AuditoriumResponseSchema, CatalogIndexSchema, TheaterSchema, WebUIStateSchema, type CatalogIndex, type WebUIState } from '../src/api/proto';
import type { Notify } from '../src/components/core/feedback';
import { toJson } from '@bufbuild/protobuf';
import { MonitorEditorRoute, PresetEditorRoute } from '../src/app/editorRoutes';
import { initialMonitorForm, type MonitorForm } from '../src/features/monitors/model';
import type { useMonitors } from '../src/features/monitors/useMonitors';
import { initialPresetForm, presetDraftTemplate, type PresetDraft, type PresetForm } from '../src/features/presets/model';
import { usePresets } from '../src/features/presets/usePresets';
import {
	draftMatching, keepReloadDraft, pageSessionStorage, reloadDraftLifetimeMs, takeReloadDraft, useReloadDraft,
	type SessionStore,
} from '../src/shared/reloadDraft';

vi.mock('../src/app/pages/MonitorEditorPage', () => ({ MonitorEditorPage: () => <div>monitor editor</div> }));
vi.mock('../src/app/pages/PresetEditorPage', () => ({ PresetEditorPage: () => <div>preset editor</div> }));

beforeEach(() => sessionStorage.clear());
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function memoryStore(): SessionStore & { values: Map<string, string> } {
	const values = new Map<string, string>();
	return {
		values,
		getItem: (key) => values.get(key) ?? null,
		setItem: (key, value) => { values.set(key, value); },
		removeItem: (key) => { values.delete(key); },
	};
}

const reload = () => act(() => { window.dispatchEvent(new Event('pagehide')); });

describe('reload drafts', () => {
	it('restores a kept draft once, and only while it is fresh', () => {
		const store = memoryStore();
		keepReloadDraft('monitor:new', { movie: 'a' }, store, 1_000);
		expect(takeReloadDraft('monitor:new', store, 1_000 + reloadDraftLifetimeMs)).toEqual({ movie: 'a' });
		expect(takeReloadDraft('monitor:new', store, 1_000)).toBeUndefined();
		keepReloadDraft('monitor:new', { movie: 'b' }, store, 1_000);
		expect(takeReloadDraft('monitor:new', store, 1_001 + reloadDraftLifetimeMs)).toBeUndefined();
		keepReloadDraft('monitor:new', { movie: 'c' }, store, 1_000);
		expect(takeReloadDraft('monitor:new', store, 999)).toBeUndefined();
		expect(store.values.size).toBe(0);
	});

	it.each(['broken', 'null', '{"value":1}', '{"savedAt":"now","value":1}', '{"savedAt":1}'])('ignores the kept text %j', (text) => {
		const store = memoryStore();
		store.values.set('cineko.draft.key', text);
		expect(takeReloadDraft('key', store, 1)).toBeUndefined();
		expect(store.values.size).toBe(0);
	});

	it('does without a storage the browser refuses', () => {
		const refusing: SessionStore = {
			getItem: () => { throw new DOMException('denied', 'SecurityError'); },
			setItem: () => { throw new DOMException('full', 'QuotaExceededError'); },
			removeItem: () => undefined,
		};
		expect(() => keepReloadDraft('key', 1, refusing)).not.toThrow();
		expect(takeReloadDraft('key', refusing)).toBeUndefined();
		expect(() => keepReloadDraft('key', 1, null)).not.toThrow();
		expect(takeReloadDraft('key', null)).toBeUndefined();
		expect(pageSessionStorage()).toBe(window.sessionStorage);
		vi.stubGlobal('window', { get sessionStorage(): Storage { throw new DOMException('denied', 'SecurityError'); } });
		expect(pageSessionStorage()).toBeNull();
	});

	it('accepts only a draft shaped like its template', () => {
		const template = { name: '', count: 0, on: false, seats: [] as string[], form: { id: '' } };
		const value = { name: 'a', count: 2, on: true, seats: ['A1'], form: { id: 'x', extra: 1 }, extra: true };
		expect(draftMatching(template, value)).toEqual({ name: 'a', count: 2, on: true, seats: ['A1'], form: { id: 'x' } });
		for (const broken of [null, 'text', [], { ...value, count: '2' }, { ...value, seats: [1] }, { ...value, seats: 'A1' }, { ...value, form: null }]) {
			expect(draftMatching(template, broken)).toBeNull();
		}
	});

	it('keeps the latest draft when the page unloads, and nothing for undefined', () => {
		let draft: unknown = { step: 1 };
		const { rerender, unmount } = renderHook(() => useReloadDraft('key', () => draft));
		draft = { step: 2 };
		rerender();
		reload();
		expect(takeReloadDraft('key')).toEqual({ step: 2 });
		draft = undefined;
		rerender();
		reload();
		expect(takeReloadDraft('key')).toBeUndefined();
		draft = { step: 3 };
		rerender();
		unmount();
		reload();
		expect(takeReloadDraft('key')).toBeUndefined();
	});
});

interface MonitorHarnessProps {
	monitorId: string | null;
	known?: boolean;
	onController?: (controller: ReturnType<typeof useMonitors>) => void;
}

function MonitorHarness({ monitorId, known = true, onController }: MonitorHarnessProps) {
	const [form, setForm] = useState<MonitorForm>(initialMonitorForm);
	const controller = {
		form, setForm,
		edit: (id: string) => {
			if (!known) return false;
			setForm({ ...initialMonitorForm, id, revision: 3, movie: 'saved movie' });
			return true;
		},
		newMonitor: () => setForm(initialMonitorForm),
	} as unknown as ReturnType<typeof useMonitors>;
	onController?.(controller);
	return (
		<>
			<MonitorEditorRoute monitorId={monitorId} movies={[]} presets={[]} controller={controller} onBack={() => undefined} />
			<output>{form.movie}</output>
		</>
	);
}

describe('monitor editor across a reload', () => {
	it('brings back a new monitor that was being written', () => {
		let controller: ReturnType<typeof useMonitors> | undefined;
		const first = render(<MonitorHarness monitorId={null} onController={(value) => { controller = value; }} />);
		act(() => controller?.setForm({ ...initialMonitorForm, movie: 'draft movie', seatCount: 3 }));
		reload();
		first.unmount();
		const second = render(<MonitorHarness monitorId={null} />);
		expect(screen.getByRole('status').textContent).toBe('draft movie');
		second.unmount();
		// The draft is restored once; a new editor opened later starts empty.
		render(<MonitorHarness monitorId={null} />);
		expect(screen.getByRole('status').textContent).toBe('');
	});

	it('waits for the monitor before it restores an edit, and ignores another monitor\'s draft', () => {
		keepReloadDraft('monitor:monitor-1', { ...initialMonitorForm, id: 'monitor-1', revision: 3, movie: 'edited movie' });
		const view = render(<MonitorHarness monitorId="monitor-1" known={false} />);
		expect(screen.queryByText('monitor editor')).toBeNull();
		view.rerender(<MonitorHarness monitorId="monitor-1" known />);
		expect(screen.getByText('monitor editor')).not.toBeNull();
		expect(screen.getByRole('status').textContent).toBe('edited movie');
		view.unmount();
		keepReloadDraft('monitor:monitor-2', { ...initialMonitorForm, id: 'monitor-3', movie: 'wrong' });
		render(<MonitorHarness monitorId="monitor-2" />);
		expect(screen.getByRole('status').textContent).toBe('saved movie');
	});

	it('keeps nothing when the editor is left inside the page', () => {
		let controller: ReturnType<typeof useMonitors> | undefined;
		const view = render(<MonitorHarness monitorId={null} onController={(value) => { controller = value; }} />);
		act(() => controller?.setForm({ ...initialMonitorForm, movie: 'abandoned' }));
		view.unmount();
		reload();
		expect(takeReloadDraft('monitor:new')).toBeUndefined();
	});
});

interface PresetHarnessProps {
	presetId: string | null;
	catalog: CatalogIndex;
	restore: (draft: PresetDraft) => void;
	onController?: (controller: ReturnType<typeof usePresets>) => void;
}

function PresetHarness({ presetId, catalog, restore, onController }: PresetHarnessProps) {
	const [form, setForm] = useState<PresetForm>(initialPresetForm);
	const [seats, setSeats] = useState<string[]>([]);
	const controller = {
		form, setForm, region: '서울', activeTheaterId: 'theater-1', auditoriumId: 'auditorium-1', pickedSeats: seats, setSeats,
		edit: (id: string) => { setForm({ ...initialPresetForm, id, name: 'saved' }); return true; },
		newPreset: () => setForm(initialPresetForm),
		restore,
	} as unknown as ReturnType<typeof usePresets>;
	onController?.(controller);
	return <PresetEditorRoute presetId={presetId} catalog={catalog} controller={controller} onBack={() => undefined} onRefreshCatalog={() => undefined} />;
}

describe('preset editor across a reload', () => {
	const loaded = create(CatalogIndexSchema, { theaters: [create(TheaterSchema, { id: 'theater-1', name: '용산', region: '서울' })] });
	const empty = create(CatalogIndexSchema);

	it('keeps the theater, auditorium, and seats, and restores them once the catalog is there', () => {
		let controller: (ReturnType<typeof usePresets> & { setSeats: (seats: string[]) => void }) | undefined;
		const first = render(<PresetHarness presetId={null} catalog={loaded} restore={vi.fn<(draft: PresetDraft) => void>()} onController={(value) => { controller = value as typeof controller; }} />);
		act(() => {
			controller?.setForm({ ...initialPresetForm, name: '주말' });
			controller?.setSeats(['E7', 'E8']);
		});
		reload();
		first.unmount();
		const restore = vi.fn<(draft: PresetDraft) => void>();
		const second = render(<PresetHarness presetId={null} catalog={empty} restore={restore} />);
		expect(restore).not.toHaveBeenCalled();
		// Reloading again before the catalog arrived keeps the same draft.
		reload();
		second.unmount();
		const third = render(<PresetHarness presetId={null} catalog={empty} restore={restore} />);
		third.rerender(<PresetHarness presetId={null} catalog={loaded} restore={restore} />);
		const expected: PresetDraft = {
			form: { ...initialPresetForm, name: '주말' }, region: '서울', theaterId: 'theater-1', auditoriumId: 'auditorium-1', pickedSeats: ['E7', 'E8'],
		};
		expect(restore).toHaveBeenCalledExactlyOnceWith(expected);
		expect(draftMatching(presetDraftTemplate, expected)).toEqual(expected);
	});

	it('restores an edited preset only for the same preset', () => {
		keepReloadDraft('preset:preset-1', { form: { id: 'preset-1', revision: 2, name: 'edited' }, region: '', theaterId: '', auditoriumId: '', pickedSeats: [] });
		const restore = vi.fn<(draft: PresetDraft) => void>();
		const view = render(<PresetHarness presetId="preset-1" catalog={loaded} restore={restore} />);
		expect(restore).toHaveBeenCalledWith(expect.objectContaining({ form: { id: 'preset-1', revision: 2, name: 'edited' } }));
		view.unmount();
		keepReloadDraft('preset:preset-2', { form: { id: 'preset-9', revision: 2, name: 'other' }, region: '', theaterId: '', auditoriumId: '', pickedSeats: [] });
		const other = vi.fn<(draft: PresetDraft) => void>();
		render(<PresetHarness presetId="preset-2" catalog={loaded} restore={other} />);
		expect(other).not.toHaveBeenCalled();
	});
});

describe('preset controller restore', () => {
	const reloadState = vi.fn<() => Promise<WebUIState>>();
	const state = create(WebUIStateSchema, {
		userId: 'user',
		catalog: create(CatalogIndexSchema, { theaters: [create(TheaterSchema, { id: 'theater-1', name: '용산', region: '서울' })] }),
	});

	it('puts back the region of a draft without a theater', () => {
		const { result } = renderHook(() => usePresets(state, 'user', reloadState, vi.fn<Notify>(), vi.fn<() => void>()));
		act(() => result.current.restore({ form: { id: '', revision: 0, name: '주말' }, region: '서울', theaterId: '', auditoriumId: '', pickedSeats: [] }));
		expect(result.current.form.name).toBe('주말');
		expect(result.current.region).toBe('서울');
		expect(result.current.activeTheaterId).toBe('');
	});

	it('loads the theater, auditorium, and seats of a draft as for a saved preset', async () => {
		const fetchMock = vi.fn<typeof fetch>().mockImplementation(async (input) => {
			if (String(input).startsWith('/api/auditoriums')) {
				return new Response(JSON.stringify(toJson(AuditoriumResponseSchema, create(AuditoriumResponseSchema))), { status: 200 });
			}
			return new Response('{}', { status: 500 });
		});
		vi.stubGlobal('fetch', fetchMock);
		const { result } = renderHook(() => usePresets(state, 'user', reloadState, vi.fn<Notify>(), vi.fn<() => void>()));
		act(() => result.current.restore({
			form: { id: 'preset-1', revision: 2, name: '주말' }, region: '서울', theaterId: 'theater-1', auditoriumId: 'auditorium-1', pickedSeats: ['E7'],
		}));
		expect(result.current.form).toEqual({ id: 'preset-1', revision: 2, name: '주말' });
		expect(result.current.activeTheaterId).toBe('theater-1');
		expect(result.current.region).toBe('서울');
		expect(result.current.pickedSeats).toEqual(['E7']);
		await waitFor(() => expect(fetchMock).toHaveBeenCalledWith('/api/auditoriums?theaterId=theater-1', expect.anything()));
	});
});
