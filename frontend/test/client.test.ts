import { create, toJson } from '@bufbuild/protobuf';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { api, errorMessage, randomID, watchProtoEvent } from '../src/api/client';
import { ResourceSchema } from '../src/api/proto';

afterEach(() => {
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
});

function consoleLog(level: 'info' | 'error') {
	return vi.spyOn(console, level).mockImplementation(() => undefined);
}

describe('client error messages', () => {
	it('surfaces authentication-required execution failures distinctly', () => {
		expect(errorMessage(new Error('CGV authentication is required'))).toBe('CGV 로그인이 필요합니다. 로그인 후 예매 찾기를 다시 시작하세요.');
	});
});

describe('answers of a newer server', () => {
	it('are read without the fields this page does not know', async () => {
		consoleLog('info');
		vi.stubGlobal('fetch', vi.fn<typeof fetch>().mockResolvedValue(new Response(JSON.stringify({
			addedLater: true, preset: { id: 'preset', name: '명당', addedLater: { nested: 1 } },
		}))));
		const resource = await api('/api/presets', ResourceSchema);
		expect(resource.resource).toMatchObject({ case: 'preset', value: { id: 'preset', name: '명당' } });
	});
});

describe('client HTTP logging', () => {
	it('propagates a request ID and logs raw fetch failures to the console', async () => {
		const logInfo = consoleLog('info');
		const logError = consoleLog('error');
		vi.stubGlobal('fetch', vi.fn<typeof fetch>().mockRejectedValue(new Error('local web server: connection refused')));

		await expect(api('/api/presets', ResourceSchema)).rejects.toThrow('connection refused');

		const attempted = JSON.parse(String(logInfo.mock.calls[0][0])) as Record<string, unknown>;
		const failed = JSON.parse(String(logError.mock.calls[0][0])) as Record<string, unknown>;
		expect(attempted.event).toBe('http.client.request.attempted');
		expect(failed.event).toBe('http.client.request.completed');
		expect(failed.ok).toBe(false);
		expect(failed.error).toContain('local web server: connection refused');
		expect(failed.request_id).toBe(attempted.request_id);
	});

	it('logs successful response status and byte counts', async () => {
		const logInfo = consoleLog('info');
		const resource = create(ResourceSchema);
		const fetchMock = vi.fn<typeof fetch>().mockResolvedValue(new Response(JSON.stringify(toJson(ResourceSchema, resource)), {
			status: 200,
			headers: { 'Content-Type': 'application/json', 'X-Request-Id': 'server-request-id' },
		}));
		vi.stubGlobal('fetch', fetchMock);

		await api('/api/presets', ResourceSchema);

		const requestHeaders = new Headers(fetchMock.mock.calls[0][1]?.headers);
		expect(requestHeaders.get('X-Request-Id')).toBeTruthy();
		const attempted = JSON.parse(String(logInfo.mock.calls[0][0])) as Record<string, unknown>;
		const completed = JSON.parse(String(logInfo.mock.calls[1][0])) as Record<string, unknown>;
		expect(completed.event).toBe('http.client.request.completed');
		expect(completed.status).toBe(200);
		expect(completed.response_bytes).toBeGreaterThan(0);
		expect(completed.request_id).toBe('server-request-id');
		expect(attempted.request_id).not.toBe('');
	});

	it('keeps raw response decode errors in the terminal completion event', async () => {
		consoleLog('info');
		const logError = consoleLog('error');
		vi.stubGlobal('fetch', vi.fn<typeof fetch>().mockResolvedValue(new Response('{not-json', {
			status: 200,
			headers: { 'Content-Type': 'application/json' },
		})));

		await expect(api('/api/presets', ResourceSchema)).rejects.toThrow('요청 실패 (200)');

		const completed = JSON.parse(String(logError.mock.calls[logError.mock.calls.length - 1]?.[0] ?? '{}')) as Record<string, unknown>;
		expect(completed.event).toBe('http.client.request.completed');
		expect(String(completed.error)).toMatch(/JSON|token|property/i);
	});

	it('correlates EventSource lifecycle and connection errors', () => {
		class TestEventSource {
			static instance: TestEventSource;
			readonly listeners = new Map<string, EventListener>();
			closed = false;
			constructor(readonly url: string) { TestEventSource.instance = this; }
			addEventListener(type: string, listener: EventListenerOrEventListenerObject) {
				this.listeners.set(type, typeof listener === 'function' ? listener : (event) => listener.handleEvent(event));
			}
			close() { this.closed = true; }
			emit(type: string) { this.listeners.get(type)?.(new Event(type)); }
		}
		const logInfo = consoleLog('info');
		const logError = consoleLog('error');
		vi.stubGlobal('EventSource', TestEventSource);
		const onError = vi.fn<(error: Error) => void>();
		const stop = watchProtoEvent('/api/catalog/seat-map:watch?auditoriumId=a', 'cineko.seat-map', ResourceSchema, vi.fn(), onError);
		TestEventSource.instance.emit('error');
		stop();

		const attempted = JSON.parse(String(logInfo.mock.calls[0][0])) as Record<string, unknown>;
		const completed = JSON.parse(String(logError.mock.calls[0][0])) as Record<string, unknown>;
		expect(TestEventSource.instance.url).toMatch(/request_id=/);
		expect(attempted.event).toBe('http.client.request.attempted');
		expect(completed.event).toBe('http.client.request.completed');
		expect(completed.status).toBe(0);
		expect(completed.error).toContain('연결이 끊어졌습니다');
		expect(onError).toHaveBeenCalledOnce();
		expect(TestEventSource.instance.closed).toBe(true);
	});

	it('treats an announced end of the stream as a normal completion', () => {
		class TestEventSource {
			static instance: TestEventSource;
			readonly listeners = new Map<string, EventListener>();
			closed = false;
			constructor(readonly url: string) { TestEventSource.instance = this; }
			addEventListener(type: string, listener: EventListenerOrEventListenerObject) {
				this.listeners.set(type, typeof listener === 'function' ? listener : (event) => listener.handleEvent(event));
			}
			close() { this.closed = true; }
			emit(type: string) { this.listeners.get(type)?.(new Event(type)); }
		}
		const logInfo = consoleLog('info');
		const logError = consoleLog('error');
		vi.stubGlobal('EventSource', TestEventSource);
		const onError = vi.fn<(error: Error) => void>();
		watchProtoEvent('/api/catalog/seat-map:watch?auditoriumId=a', 'cineko.seat-map', ResourceSchema, vi.fn(), onError);

		TestEventSource.instance.emit('cineko.seat-map.end');
		// A browser may still report the closed connection afterwards.
		TestEventSource.instance.emit('error');

		const completed = JSON.parse(String(logInfo.mock.calls[1][0])) as Record<string, unknown>;
		expect(TestEventSource.instance.closed).toBe(true);
		expect(completed.event).toBe('http.client.request.completed');
		expect(completed.status).toBe(200);
		expect(logError).not.toHaveBeenCalled();
		expect(onError).not.toHaveBeenCalled();
	});
});

describe('randomID', () => {
	const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

	it('uses the platform generator where the page is a secure context', () => {
		const platform = vi.spyOn(crypto, 'randomUUID').mockReturnValue('11111111-1111-4111-8111-111111111111');
		expect(randomID()).toBe('11111111-1111-4111-8111-111111111111');
		platform.mockRestore();
	});

	it('still returns distinct UUIDs on plain HTTP, where crypto.randomUUID is missing', () => {
		const original = crypto.randomUUID;
		Object.defineProperty(crypto, 'randomUUID', { value: undefined, configurable: true });
		try {
			const first = randomID();
			const second = randomID();
			expect(first).toMatch(uuid);
			expect(second).toMatch(uuid);
			expect(first).not.toBe(second);
		} finally {
			Object.defineProperty(crypto, 'randomUUID', { value: original, configurable: true });
		}
	});
});
