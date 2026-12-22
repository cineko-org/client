import { create, toJson, type Message } from '@bufbuild/protobuf';
import { TimestampSchema } from '@bufbuild/protobuf/wkt';
import type { GenMessage } from '@bufbuild/protobuf/codegenv2';
import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { settingsBridge } from '../src/api/client';
import { encodeDesktopProto } from '../src/api/desktop';
import {
	AppEventSchema, AuditoriumIdentitySchema, AuditoriumResponseSchema, AuditoriumSchema, CatalogIndexSchema,
	CgvAuditoriumIdentitySchema, CgvTheaterIdentitySchema,
	MonitorSchema, MonitorStateSchema, ResolutionSchema,
	ResourceSchema, SettingsSchema, StateSchema as CollectionStateSchema, TheaterIdentitySchema, TheaterSchema, WebUIAccountStateSchema,
	WebUISeatMapResponseSchema, WebUIActionStatusSchema, WebUIResourceListSchema, WebUIStateSchema,
} from '../src/api/proto';
import type { WebUIState } from '../src/api/proto';
import { emptyAppState } from '../src/features/application/model';
import { useApplicationState } from '../src/features/application/useApplicationState';
import { useMonitorCommands } from '../src/features/monitors/useMonitorCommands';
import { useMonitorEditor } from '../src/features/monitors/useMonitorEditor';
import { useNotifications } from '../src/features/notifications/useNotifications';
import { seatMapInitialEventTimeoutMs, usePresetCatalog } from '../src/features/presets/usePresetCatalog';
import { useHookSettings } from '../src/features/settings/useHookSettings';

afterEach(() => {
	vi.useRealTimers();
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
});

const response = (value: unknown, status = 200) => new Response(JSON.stringify(value), {
	status,
	headers: { 'Content-Type': 'application/json' },
});

const protoResponse = <T extends Message>(schema: GenMessage<T>, message: T, status = 200) => response(toJson(schema, message), status);

const testTheaterIdentity = (siteNo: string) => create(TheaterIdentitySchema, {
	provider: { case: 'cgv', value: create(CgvTheaterIdentitySchema, { siteNo }) },
});

const testAuditoriumIdentity = (siteNo: string, screenNo: string) => create(AuditoriumIdentitySchema, {
	provider: { case: 'cgv', value: create(CgvAuditoriumIdentitySchema, { siteNo, screenNo }) },
});

const emitSeatMapResponse = (source: { emit(type: string, data: string): void }, value: unknown) => {
	source.emit('cineko.seat-map', JSON.stringify(value));
};

const readySeatMapResponse = (auditoriumId: string, label = 'A1') => ({
	resolution: {
		snapshot: {
			id: `snapshot-${auditoriumId}`,
			auditoriumId,
			layoutHash: 'a'.repeat(64),
			capacity: 1,
			layout: { seats: [{ id: `seat-${auditoriumId}`, auditoriumId, label }] },
			observedAt: '2026-08-23T00:00:00Z',
		},
		state: { idle: {} },
	},
});

const queuedSeatMapResolution = () => create(ResolutionSchema, {
	state: create(CollectionStateSchema, { state: { case: 'queued', value: {} } }),
});

describe('monitor editor controller', () => {
	it('retries one monitor create command with the same idempotency key', async () => {
		const monitor = create(MonitorSchema, {
			id: 'command', userId: 'user', movieId: 'movie', movieTitle: 'Movie', presetId: 'preset',
			state: create(MonitorStateSchema, { state: { case: 'pending', value: {} } }),
		});
		const resource = create(ResourceSchema, { resource: { case: 'monitor', value: monitor } });
		const fetchMock = vi.fn<typeof fetch>()
			.mockResolvedValueOnce(response({ error: { message: 'temporary failure' } }, 503))
			.mockResolvedValueOnce(protoResponse(ResourceSchema, resource, 202));
		vi.stubGlobal('fetch', fetchMock);
		const reload = vi.fn<() => Promise<WebUIState>>().mockResolvedValue(emptyAppState);
		const notify = vi.fn<(message: string) => void>();
		const onSaved = vi.fn<() => void>();
		const { result } = renderHook(() => useMonitorEditor(
			emptyAppState, 'user', reload, notify, onSaved,
		));
		act(() => result.current.setForm({
			...result.current.form,
			movieId: 'movie', movie: 'Movie', presetId: 'preset', weekdays: ['4'],
		}));

		await act(async () => result.current.requestCreate());
		await act(async () => result.current.requestCreate());

		expect(fetchMock).toHaveBeenCalledTimes(2);
		const first = JSON.parse(String(fetchMock.mock.calls[0][1]?.body)) as { mutation?: { commandId?: string } };
		const second = JSON.parse(String(fetchMock.mock.calls[1][1]?.body)) as { mutation?: { commandId?: string } };
		expect(first.mutation?.commandId).toBeTruthy();
		expect(second.mutation?.commandId).toBe(first.mutation?.commandId);
		expect(fetchMock.mock.calls[0][0]).toBe('/api/monitors');
		expect(onSaved).toHaveBeenCalledOnce();
	});
});

describe('monitor save warnings', () => {
	it('warns after saving without holding the save back', async () => {
		vi.stubGlobal('fetch', vi.fn<typeof fetch>().mockResolvedValue(protoResponse(ResourceSchema, create(ResourceSchema))));
		const notify = vi.fn<(message: string, options?: { tone?: string }) => void>();
		const onSaved = vi.fn<() => void>();
		const account = create(WebUIAccountStateSchema, { state: { case: 'unauthenticated', value: {} } });
		const { result } = renderHook(() => useMonitorEditor(
			emptyAppState, 'user', async () => emptyAppState, notify, onSaved, async () => ({ account, announced: false }),
		));
		act(() => result.current.setForm({ ...result.current.form, movieId: 'movie', movie: 'Movie', presetId: 'preset' }));
		await act(async () => result.current.requestCreate());
		expect(onSaved).toHaveBeenCalledOnce();
		expect(notify).toHaveBeenCalledWith(expect.stringMatching(/시작했습니다\..*CGV 로그인.*외부 알림이 없습니다/), { tone: 'warning', important: true });
	});

	it('reads the saved notification targets, and nothing when they cannot be read', async () => {
		const bridge = settingsBridge();
		const read = vi.spyOn(bridge, 'GetHookSettings').mockResolvedValue(encodeDesktopProto(SettingsSchema, create(SettingsSchema)));
		const { result } = renderHook(() => useHookSettings(false, () => undefined));
		await expect(result.current.readAnnouncesHeldSeats()).resolves.toBe(false);
		read.mockRejectedValue(new Error('offline'));
		await expect(result.current.readAnnouncesHeldSeats()).resolves.toBeUndefined();
	});
});

describe('application connection controller', () => {
	it('distinguishes unavailable from stale data and recovers on retry', async () => {
		const fetchMock = vi.fn<typeof fetch>().mockRejectedValue(new Error('local service unavailable'));
		vi.stubGlobal('fetch', fetchMock);
		const notify = vi.fn<(message: string) => void>();
		const loadNotices = vi.fn<(userId: string) => Promise<void>>().mockResolvedValue(undefined);
		const { result } = renderHook(() => useApplicationState(notify, loadNotices));

		await waitFor(() => expect(result.current.connection.status).toBe('unavailable'));
		expect(result.current.connection.lastSuccessfulAt).toBe('');

		fetchMock.mockImplementation((input) => {
			const path = String(input);
			if (path === '/api/server/user') return Promise.resolve(response({ userId: 'user-1', displayName: '김운영', operator: true }));
			if (path.startsWith('/api/state')) return Promise.resolve(protoResponse(WebUIStateSchema, emptyAppState));
			if (path === '/api/runtime') return Promise.resolve(response({ state: 'login_required', reason: 'login required', account: { unauthenticated: {} }, tasks: { tasks: [] } }));
			if (path === '/api/account') return Promise.resolve(protoResponse(WebUIAccountStateSchema, create(WebUIAccountStateSchema, { state: { case: 'unauthenticated', value: {} } })));
			return Promise.resolve(response([]));
		});
		await act(async () => result.current.retryConnection());
		await waitFor(() => expect(result.current.connection.status).toBe('ready'));
		expect(result.current.connection.lastSuccessfulAt).toBeTruthy();

		fetchMock.mockRejectedValueOnce(new Error('local service timeout'));
		await act(async () => {
			await expect(result.current.reload()).rejects.toThrow('local service timeout');
		});
		expect(result.current.connection.status).toBe('stale');
		expect(result.current.state).toEqual(emptyAppState);
	});
});

describe('monitor command controller', () => {
	it('requires acknowledgement for payment retries and locks concurrent mutations', async () => {
		const triggered = create(MonitorSchema, {
			id: 'triggered', userId: 'user', state: create(MonitorStateSchema, { state: { case: 'triggered', value: {} } }),
		});
		const pending = create(MonitorSchema, {
			id: 'pending', userId: 'user', state: create(MonitorStateSchema, { state: { case: 'pending', value: {} } }),
		});
		const state = create(WebUIStateSchema, {
			userId: 'user',
			resources: [
				create(ResourceSchema, { resource: { case: 'monitor', value: triggered } }),
				create(ResourceSchema, { resource: { case: 'monitor', value: pending } }),
			],
		});
		let resolveRun: ((value: Response) => void) | undefined;
		const fetchMock = vi.fn<typeof fetch>(() => new Promise<Response>((resolve) => { resolveRun = resolve; }));
		vi.stubGlobal('fetch', fetchMock);
		const reload = vi.fn<() => Promise<WebUIState>>().mockResolvedValue(emptyAppState);
		const notify = vi.fn<(message: string) => void>();
		const { result } = renderHook(() => useMonitorCommands(state, 'user', reload, notify));

		act(() => result.current.retry('triggered'));
		expect(fetchMock).not.toHaveBeenCalled();
		expect(result.current.retryMonitor?.id).toBe('triggered');
		await act(async () => result.current.confirmRetry());
		expect(fetchMock).not.toHaveBeenCalled();

		act(() => result.current.setRetryAcknowledged(true));
		let retry: Promise<void>;
		act(() => { retry = result.current.confirmRetry(); });
		await waitFor(() => expect(result.current.mutationId).toBe('triggered'));
		act(() => result.current.retry('pending'));
		expect(fetchMock).toHaveBeenCalledTimes(1);
		resolveRun?.(protoResponse(WebUIActionStatusSchema, create(WebUIActionStatusSchema, { result: { case: 'started', value: {} } }), 202));
		await act(async () => retry!);
		expect(result.current.mutationId).toBeNull();
	});
});

describe('settings controllers', () => {
	it('does not save hook forms before stored settings finish loading', async () => {
		let resolveHooks: ((value: string) => void) | undefined;
		const bridge = settingsBridge();
		vi.spyOn(bridge, 'GetHookSettings').mockImplementation(() => new Promise((resolve) => { resolveHooks = resolve; }));
		const saveHooks = vi.spyOn(bridge, 'SaveHookSettings').mockResolvedValue('{}');
		const notify = vi.fn<(message: string) => void>();
		const { result } = renderHook(() => useHookSettings(true, notify));

		await waitFor(() => expect(result.current.loadState).toBe('loading'));
		await act(async () => { await result.current.save(); });
		expect(saveHooks).not.toHaveBeenCalled();

		resolveHooks?.(encodeDesktopProto(SettingsSchema, create(SettingsSchema)));
		await waitFor(() => expect(result.current.loadState).toBe('ready'));
	});
});


describe('notification controller', () => {
	it('loads durable events and persists read and clear actions', async () => {
		const event = create(AppEventSchema, {
			id: 'event', userId: 'user', kind: 'monitor.completed', tone: { case: 'success', value: {} },
			message: 'done', createdAt: { seconds: 1_786_320_000n, nanos: 0 },
		});
		const events = create(WebUIResourceListSchema, {
			resources: [create(ResourceSchema, { resource: { case: 'appEvent', value: event } })],
		});
		const fetchMock = vi.fn<typeof fetch>()
			.mockResolvedValueOnce(protoResponse(WebUIResourceListSchema, events))
			.mockResolvedValueOnce(protoResponse(WebUIActionStatusSchema, create(WebUIActionStatusSchema, { result: { case: 'completed', value: {} } })))
      .mockResolvedValueOnce(protoResponse(WebUIResourceListSchema, create(WebUIResourceListSchema, { resources: [create(ResourceSchema, { resource: { case: 'appEvent', value: { ...event, readAt: create(TimestampSchema, { seconds: 1n }) } } })] })))
      .mockResolvedValueOnce(protoResponse(WebUIActionStatusSchema, create(WebUIActionStatusSchema, { result: { case: 'completed', value: {} } })))
      .mockResolvedValueOnce(protoResponse(WebUIResourceListSchema, create(WebUIResourceListSchema)));
		vi.stubGlobal('fetch', fetchMock);
		const { result } = renderHook(() => useNotifications());

		await act(async () => result.current.load('user'));
		expect(result.current.notices).toEqual([expect.objectContaining({ id: 'event', read: false })]);
		await act(async () => result.current.markRead());
		expect(result.current.notices[0].read).toBe(true);
		await act(async () => result.current.clear());
		expect(result.current.notices).toEqual([]);
		expect(fetchMock.mock.calls.map(([path]) => path)).toEqual([
			'/api/events', '/api/events/read', '/api/events', '/api/events', '/api/events',
		]);
	});
	it('saves a repeated important message once a minute, so a retry loop cannot fill the store', async () => {
		vi.useFakeTimers({ toFake: ['Date'] });
		try {
			vi.setSystemTime(new Date('2026-12-20T00:00:00Z'));
			const saved = create(AppEventSchema, { id: 'saved', userId: 'user', kind: 'ui.feedback', message: 'failed' });
			const fetchMock = vi.fn<typeof fetch>()
				.mockImplementation(async () => protoResponse(ResourceSchema, create(ResourceSchema, { resource: { case: 'appEvent', value: saved } })));
			vi.stubGlobal('fetch', fetchMock);
			const { result } = renderHook(() => useNotifications());

			await act(async () => { result.current.notify('failed', { tone: 'error', important: true }); });
			await act(async () => { result.current.notify('failed', { tone: 'error', important: true }); });
			await act(async () => { result.current.notify('other', { important: true }); });
			await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
			vi.setSystemTime(new Date('2026-12-20T00:01:01Z'));
			await act(async () => { result.current.notify('other', { important: true }); });
			await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(3));
			expect(result.current.feedback?.message).toBe('other');
		} finally {
			vi.useRealTimers();
		}
	});
});

describe('preset catalog controller', () => {
	class FakeEventSource {
		static instances: FakeEventSource[] = [];
		onerror: ((event: Event) => void) | null = null;
		readonly listeners = new Map<string, EventListener>();
		closed = false;

		constructor(readonly url: string) {
			FakeEventSource.instances.push(this);
		}

		addEventListener(type: string, listener: EventListenerOrEventListenerObject) {
			this.listeners.set(type, typeof listener === 'function' ? listener : (event) => listener.handleEvent(event));
		}

		close() { this.closed = true; }

		emit(type: string, data: string) {
			this.listeners.get(type)?.(new MessageEvent(type, { data }));
		}
	}

	beforeEach(() => {
		vi.stubGlobal('fetch', vi.fn<typeof fetch>().mockImplementation(
			() => Promise.resolve(protoResponse(ResolutionSchema, queuedSeatMapResolution(), 202)),
		));
	});

	it('aborts an older theater request before applying the newer selection', async () => {
		let call = 0;
		const fetchMock = vi.fn<typeof fetch>((_input, init) => {
			call++;
			if (call === 1) {
				return new Promise<Response>((_resolve, reject) => {
					init?.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')));
				});
			}
			return Promise.resolve(protoResponse(AuditoriumResponseSchema, create(AuditoriumResponseSchema, {
				auditoriums: [create(AuditoriumSchema, { id: 'second', theaterId: 'theater-b', identity: testAuditoriumIdentity('2', '1'), name: 'IMAX', capacity: 1 })],
			})));
		});
		vi.stubGlobal('fetch', fetchMock);
		const state = create(WebUIStateSchema, {
			userId: 'user',
			catalog: create(CatalogIndexSchema, {
				theaters: [
					create(TheaterSchema, { id: 'theater-a', providerId: 'cgv', identity: testTheaterIdentity('1'), region: '서울', name: 'A' }),
					create(TheaterSchema, { id: 'theater-b', providerId: 'cgv', identity: testTheaterIdentity('2'), region: '서울', name: 'B' }),
				],
			}),
		});
		const notify = vi.fn<(message: string) => void>();
		const { result } = renderHook(() => usePresetCatalog(state, notify));
		act(() => result.current.setRegion('서울'));
		let first: Promise<void>;
		act(() => { first = result.current.setTheater('A'); });
		await act(async () => result.current.setTheater('B'));
		await act(async () => first!);
		expect(result.current.theater).toBe('B');
		expect(result.current.activeTheaterId).toBe('theater-b');
		expect(result.current.auditoriums.map((item) => item.id)).toEqual(['second']);
		expect(notify).not.toHaveBeenCalled();
	});

	it('uses one typed stream for auditorium state without client-side polling', async () => {
		FakeEventSource.instances = [];
		vi.stubGlobal('EventSource', FakeEventSource);
		const notify = vi.fn<(message: string) => void>();
		const state = create(WebUIStateSchema, {
			userId: 'user',
			catalog: create(CatalogIndexSchema, {
				auditoriums: [create(AuditoriumSchema, {
					id: 'auditorium-1', theaterId: 'theater-1',
					identity: testAuditoriumIdentity('1', '1'), name: 'IMAX', capacity: 1,
					currentLayoutHash: 'catalog-hash',
				})],
			}),
		});
		const { result } = renderHook(() => usePresetCatalog(state, notify));
		let pending: Promise<void>;
		act(() => { pending = result.current.setAuditorium('auditorium-1'); });
		await waitFor(() => expect(FakeEventSource.instances).toHaveLength(1));
		const source = FakeEventSource.instances[0];
		expect(source.url).toMatch(/^\/api\/catalog\/seat-map:watch\?auditoriumId=auditorium-1&request_id=[^&]+$/);
		expect(vi.mocked(fetch)).toHaveBeenCalledWith('/api/catalog/seat-map', expect.objectContaining({ method: 'POST' }));
		const resolution = queuedSeatMapResolution();
		act(() => source.emit('cineko.seat-map', JSON.stringify(toJson(
			WebUISeatMapResponseSchema,
			create(WebUISeatMapResponseSchema, { resolution }),
		))));
		await act(async () => pending!);
		expect(vi.mocked(fetch)).toHaveBeenCalledTimes(1);
		expect(FakeEventSource.instances).toHaveLength(1);
		expect(result.current.catalogMessage).toBe('좌석 배치 수집을 기다리고 있습니다.');
		expect(result.current.seatMapLoadState).toBe('pending');
		expect(result.current.seatMap).toBeNull();
		expect(notify).not.toHaveBeenCalled();
	});

	it('renders a ready snapshot and rejects an idle state without one', async () => {
		FakeEventSource.instances = [];
		vi.stubGlobal('EventSource', FakeEventSource);
		vi.stubGlobal('fetch', vi.fn<typeof fetch>()
			.mockResolvedValueOnce(response(readySeatMapResponse('ready').resolution))
			.mockResolvedValueOnce(protoResponse(ResolutionSchema, queuedSeatMapResolution(), 202)));
		const { result } = renderHook(() => usePresetCatalog(create(WebUIStateSchema), vi.fn()));
		let ready: Promise<void>;
		act(() => { ready = result.current.setAuditorium('ready'); });
		await act(async () => ready!);
		expect(result.current.seatMap?.layout?.seats[0].label).toBe('A1');
		expect(result.current.catalogMessage).toBe('저장된 좌석 배치를 불러왔습니다.');
		expect(result.current.seatMapLoadState).toBe('cached');
		expect(FakeEventSource.instances).toHaveLength(0);

		let invalid: Promise<void>;
		act(() => { invalid = result.current.setAuditorium('invalid'); });
		await waitFor(() => expect(FakeEventSource.instances).toHaveLength(1));
		const invalidSource = FakeEventSource.instances[0];
		act(() => emitSeatMapResponse(invalidSource, { resolution: { state: { idle: {} } } }));
		await act(async () => invalid!);
		expect(invalidSource.closed).toBe(true);
		expect(result.current.seatMap).toBeNull();
		expect(result.current.catalogMessage).toBe('Cineko가 올바르지 않은 좌석 배치 상태를 보냈습니다.');
		expect(result.current.seatMapLoadState).toBe('error');
		expect(result.current.loadingCatalog).toBe(false);
	});

	it('stops waiting when the local service sends no initial seat-map state', async () => {
		vi.useFakeTimers();
		FakeEventSource.instances = [];
		vi.stubGlobal('EventSource', FakeEventSource);
		const { result } = renderHook(() => usePresetCatalog(create(WebUIStateSchema), vi.fn()));
		let pending: Promise<void>;
		act(() => { pending = result.current.setAuditorium('silent'); });
		await act(async () => vi.advanceTimersByTimeAsync(1));
		expect(FakeEventSource.instances).toHaveLength(1);
		expect(result.current.seatMapLoadState).toBe('loading');
		await act(async () => vi.advanceTimersByTimeAsync(seatMapInitialEventTimeoutMs));
		await act(async () => pending!);
		expect(FakeEventSource.instances[0].closed).toBe(true);
		expect(result.current.loadingCatalog).toBe(false);
		expect(result.current.seatMapLoadState).toBe('error');
		expect(result.current.catalogMessage).toBe('좌석 배치 상태를 받지 못했습니다. 다시 시도하세요.');
	});

	it('does not apply an event queued by a closed older stream', async () => {
		FakeEventSource.instances = [];
		vi.stubGlobal('EventSource', FakeEventSource);
		const { result } = renderHook(() => usePresetCatalog(create(WebUIStateSchema), vi.fn()));
		let first: Promise<void>;
		act(() => { first = result.current.setAuditorium('first'); });
		await waitFor(() => expect(FakeEventSource.instances).toHaveLength(1));
		const firstSource = FakeEventSource.instances[0];
		act(() => emitSeatMapResponse(firstSource, {
			resolution: { state: { queued: { queuedAt: '2026-08-23T00:00:00Z', trigger: { operatorRequest: {} } } } },
		}));
		await act(async () => first!);

		let second: Promise<void>;
		act(() => { second = result.current.setAuditorium('second'); });
		await waitFor(() => expect(FakeEventSource.instances).toHaveLength(2));
		const secondSource = FakeEventSource.instances[1];
		expect(firstSource.closed).toBe(true);
		act(() => emitSeatMapResponse(firstSource, readySeatMapResponse('first', 'OLD')));
		expect(result.current.seatMap).toBeNull();
		act(() => emitSeatMapResponse(secondSource, readySeatMapResponse('second', 'NEW')));
		await act(async () => second!);
		expect(result.current.seatMap?.auditoriumId).toBe('second');
		expect(result.current.seatMap?.layout?.seats[0].label).toBe('NEW');
	});


});
