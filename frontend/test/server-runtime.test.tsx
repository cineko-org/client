import { MantineProvider } from '@mantine/core';
import { act, cleanup, fireEvent, render, renderHook, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { settingsBridge, watchDataChanged } from '../src/api/client';
import { changeStreamReopenDelay, readServerInfo, serverBridge, signOut, signOutPath } from '../src/api/server';
import { SettingsPage } from '../src/app/pages/SettingsPage';
import { cinekoTheme } from '../src/app/theme';
import { useServerRuntime } from '../src/features/application/useServerRuntime';
import { scannerUsageDescription } from '../src/features/settings/scannerModel';
import { useScannerSettings } from '../src/features/settings/useScannerSettings';
import { AppShellView } from '../src/features/shell/ui/AppShellView';
import { unauthenticatedAccount } from '../src/stories/fixtures';

function respond(routes: Record<string, { status?: number; body: string }>) {
	const fetchMock = vi.fn<typeof fetch>().mockImplementation(async (input, init) => {
		const route = routes[`${init?.method ?? 'GET'} ${String(input)}`];
		if (!route) return new Response('not found', { status: 404 });
		return new Response(route.body, { status: route.status ?? 200 });
	});
	vi.stubGlobal('fetch', fetchMock);
	return fetchMock;
}

const scannerSettings = JSON.stringify({ url: 'http://soxy.local:8080', hasToken: true });

beforeEach(() => {
	vi.stubGlobal('matchMedia', vi.fn<(query: string) => MediaQueryList>().mockImplementation((query) => ({
		matches: false, media: query, onchange: null,
		addEventListener: () => undefined, removeEventListener: () => undefined,
		addListener: () => undefined, removeListener: () => undefined,
		dispatchEvent: () => true,
	})));
	// Mantine's Select measures itself, and jsdom has no ResizeObserver.
	vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} });
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

describe('server settings bridge', () => {
	it('is the settings bridge of the page', () => {
		expect(settingsBridge()).toBe(serverBridge());
	});

	it('reads the signed-in user and saves Soxy settings over HTTP', async () => {
		const fetchMock = respond({
			'GET /api/server/user': { body: '{"userId":"user-1","displayName":"김운영","operator":true}' },
			'PUT /api/server/settings/scanner': { body: scannerSettings },
		});
		const bridge = serverBridge();
		await expect(bridge.GetUser()).resolves.toEqual({ userId: 'user-1', displayName: '김운영', operator: true, development: false });
		const input = JSON.stringify({ url: 'http://soxy.local:8080', token: 'secret' });
		await expect(bridge.SaveScannerSettings(input)).resolves.toBe(scannerSettings);
		const [, init] = fetchMock.mock.calls[1];
		expect(init?.body).toBe(input);
		expect(new Headers(init?.headers).get('Content-Type')).toBe('application/json');
	});

	it('rejects with the server message, or the status when the body is not the error shape', async () => {
		respond({
			'PUT /api/server/settings/scanner': { status: 422, body: '{"error":{"message":"Soxy returned HTTP 401 (unauthorized)"}}' },
			'GET /api/server/settings/hooks': { status: 403, body: 'host is not allowed' },
			'GET /api/server/user': { body: '{"userId":""}' },
		});
		const bridge = serverBridge();
		await expect(bridge.SaveScannerSettings('{}')).rejects.toThrow('Soxy returned HTTP 401 (unauthorized)');
		await expect(bridge.GetHookSettings()).rejects.toThrow('요청 실패 (403)');
		await expect(bridge.GetUser()).rejects.toThrow('로그인 사용자 응답');
	});

	it('treats a user without a name or role as a non-operator', async () => {
		respond({ 'GET /api/server/user': { body: '{"userId":"user-2","displayName":7,"operator":"yes","development":"yes"}' } });
		await expect(serverBridge().GetUser()).resolves.toEqual({ userId: 'user-2', displayName: '', operator: false, development: false });
	});

	it('reads whether the development user stands in for the sign-in proxy', async () => {
		respond({ 'GET /api/server/user': { body: '{"userId":"local-dev","displayName":"local-dev","operator":true,"development":true}' } });
		await expect(serverBridge().GetUser()).resolves.toEqual({ userId: 'local-dev', displayName: 'local-dev', operator: true, development: true });
	});

	it('signs out through the proxy and then the rawsector site', () => {
		const assign = vi.fn<(url: string) => void>();
		signOut({ assign });
		expect(assign).toHaveBeenCalledWith(signOutPath);
		const target = new URL(signOutPath, 'https://cineko.rawsector.com');
		expect(target.origin + target.pathname).toBe('https://cineko.rawsector.com/oauth2/sign_out');
		expect(target.searchParams.get('rd')).toBe('https://www.rawsector.com/api/auth/logout');
	});

	it('accepts only a complete server state', async () => {
		respond({ 'GET /api/server/info': { body: '{"version":"2.8.10","bookingEgress":"soxy","browserView":true}' } });
		await expect(readServerInfo()).resolves.toEqual({ version: '2.8.10', bookingEgress: 'soxy', browserView: true });
		respond({ 'GET /api/server/info': { body: '{"version":"2.8.10","bookingEgress":"vpn","browserView":true}' } });
		await expect(readServerInfo()).rejects.toThrow('서버 상태 응답');
	});
});

describe('stored-data change subscription', () => {
	it('uses the change stream and closes it on unsubscribe', () => {
		const sources: FakeEventSource[] = [];
		class FakeEventSource {
			listeners = new Map<string, () => void>();
			closed = false;
			constructor(readonly url: string) { sources.push(this); }
			addEventListener(name: string, listener: () => void) { this.listeners.set(name, listener); }
			close() { this.closed = true; }
		}
		vi.stubGlobal('EventSource', FakeEventSource);
		const callback = vi.fn<() => void>();
		const unsubscribe = watchDataChanged(callback);
		expect(sources[0].url).toBe('/api/server/changes');
		sources[0].listeners.get('data:changed')?.();
		expect(callback).toHaveBeenCalledTimes(1);
		unsubscribe?.();
		expect(sources[0].closed).toBe(true);
	});

	it('hears catalog changes on the same stream when asked', () => {
		const sources: FakeEventSource[] = [];
		class FakeEventSource {
			listeners = new Map<string, () => void>();
			constructor(readonly url: string) { sources.push(this); }
			addEventListener(name: string, listener: () => void) { this.listeners.set(name, listener); }
			close() { /* closed */ }
		}
		vi.stubGlobal('EventSource', FakeEventSource);
		const data = vi.fn<() => void>();
		const catalog = vi.fn<() => void>();
		watchDataChanged(data, catalog);
		expect(sources).toHaveLength(1);
		sources[0].listeners.get('catalog:changed')?.();
		expect(catalog).toHaveBeenCalledTimes(1);
		expect(data).not.toHaveBeenCalled();
	});

	it('opens a stream that gave up again and catches up on what it missed', () => {
		vi.useFakeTimers();
		try {
			const sources: FakeEventSource[] = [];
			class FakeEventSource {
				listeners = new Map<string, () => void>();
				readyState = 1;
				closed = false;
				constructor(readonly url: string) { sources.push(this); }
				addEventListener(name: string, listener: () => void) { this.listeners.set(name, listener); }
				close() { this.closed = true; this.readyState = 2; }
			}
			vi.stubGlobal('EventSource', FakeEventSource);
			const callback = vi.fn<() => void>();
			const catalog = vi.fn<() => void>();
			const unsubscribe = watchDataChanged(callback, catalog);
			expect(sources[0].listeners.has('open')).toBe(false);
			// EventSource retries a dropped connection by itself.
			sources[0].readyState = 0;
			sources[0].listeners.get('error')?.();
			vi.advanceTimersByTime(changeStreamReopenDelay);
			expect(sources).toHaveLength(1);
			// An expired sign-in answers 401, and EventSource gives up.
			sources[0].readyState = 2;
			sources[0].listeners.get('error')?.();
			vi.advanceTimersByTime(changeStreamReopenDelay - 1);
			expect(sources).toHaveLength(1);
			vi.advanceTimersByTime(1);
			expect(sources).toHaveLength(2);
			expect(callback).not.toHaveBeenCalled();
			sources[1].listeners.get('open')?.();
			expect(callback).toHaveBeenCalledTimes(1);
			expect(catalog).toHaveBeenCalledTimes(1);
			sources[1].listeners.get('data:changed')?.();
			expect(callback).toHaveBeenCalledTimes(2);
			// A stream closed by unsubscribing stays closed.
			sources[1].readyState = 2;
			sources[1].listeners.get('error')?.();
			unsubscribe?.();
			vi.advanceTimersByTime(changeStreamReopenDelay);
			expect(sources).toHaveLength(2);
			expect(sources[1].closed).toBe(true);
			sources[1].listeners.get('error')?.();
			vi.advanceTimersByTime(changeStreamReopenDelay);
			expect(sources).toHaveLength(2);
		} finally {
			vi.useRealTimers();
		}
	});

	it('stays off where the browser has no EventSource', () => {
		vi.stubGlobal('EventSource', undefined);
		expect(watchDataChanged(vi.fn<() => void>())).toBeUndefined();
	});
});

describe('server settings', () => {
	it('loads Soxy settings through HTTP and maps a rejected token to the 401 guidance', async () => {
		respond({
			'GET /api/server/settings/scanner': { body: scannerSettings },
			'PUT /api/server/settings/scanner': { status: 422, body: '{"error":{"message":"Soxy returned HTTP 401 (unauthorized)"}}' },
		});
		const { result } = renderHook(() => useScannerSettings());
		await waitFor(() => expect(result.current.state.phase).toBe('ready'));
		expect(result.current.form.url).toBe('http://soxy.local:8080');
		await act(async () => result.current.save());
		expect(result.current.state.message).toContain('401');
	});

	it('describes which CGV traffic Soxy carries for each booking policy', () => {
		expect(scannerUsageDescription()).toContain('결제에는 사용하지 않습니다');
		expect(scannerUsageDescription('soxy')).toContain('모두 사용합니다');
		expect(scannerUsageDescription('blocked')).toContain('열리지 않습니다');
		expect(scannerUsageDescription('direct')).toContain('직접 연결');
	});

	it('reports the booking policy and opens the remote browser only when the server provides one', async () => {
		const open = vi.fn<typeof window.open>();
		vi.stubGlobal('open', open);
		respond({ 'GET /api/server/info': { body: '{"version":"2.8.10","bookingEgress":"blocked","browserView":true}' } });
		const { result } = renderHook(() => useServerRuntime());
		expect(result.current.openBrowserView).toBeUndefined();
		await waitFor(() => expect(result.current.bookingEgress).toBe('blocked'));
		result.current.openBrowserView?.();
		expect(open).toHaveBeenCalledWith('/browser/', 'cineko-browser-view');

		respond({ 'GET /api/server/info': { body: '{"version":"2.8.10","bookingEgress":"soxy","browserView":false}' } });
		await act(async () => { await result.current.reload(); });
		expect(result.current.bookingEgress).toBe('soxy');
		expect(result.current.openBrowserView).toBeUndefined();
	});
});

const noop = () => undefined;

describe('server screens', () => {
	it('shows the Soxy policy and the remote browser entry in the settings', () => {
		respond({});
		const openBrowserView = vi.fn<() => void>();
		render(
			<MantineProvider theme={cinekoTheme}>
				<SettingsPage
					account={unauthenticatedAccount} onAuthenticate={noop}
					hookForms={[]} hookLoadState="ready" hookSaving={false}
					onHookAdd={noop} onHookReload={noop} onHookChange={noop} onHookRemove={noop} onHookSave={noop}
					serverRuntime={{ bookingEgress: 'soxy', onOpenBrowserView: openBrowserView, onSoxySaved: noop }}
					operator
				/>
			</MantineProvider>,
		);
		expect(screen.queryByText('예매용 프록시')).toBeNull();
		expect(screen.getByText(/결제에 모두 사용합니다/)).not.toBeNull();
		fireEvent.click(screen.getByRole('button', { name: '원격 브라우저 열기' }));
		expect(openBrowserView).toHaveBeenCalledTimes(1);
	});

	it('leaves the scanner settings out for a person who is not an operator', () => {
		const fetchMock = respond({});
		render(
			<MantineProvider theme={cinekoTheme}>
				<SettingsPage
					account={unauthenticatedAccount} onAuthenticate={noop}
					hookForms={[]} hookLoadState="ready" hookSaving={false}
					onHookAdd={noop} onHookReload={noop} onHookChange={noop} onHookRemove={noop} onHookSave={noop}
					serverRuntime={{ bookingEgress: 'soxy', onSoxySaved: noop }}
					operator={false}
				/>
			</MantineProvider>,
		);
		expect(screen.queryByText(/결제에 모두 사용합니다/)).toBeNull();
		expect(fetchMock.mock.calls.some(([input]) => String(input).includes('/settings/scanner'))).toBe(false);
	});

	it('shows the remote browser action in the header only when it can open', () => {
		const openBrowserView = vi.fn<() => void>();
		const shell = (onOpenBrowserView?: () => void) => (
			<MantineProvider theme={cinekoTheme}>
				<AppShellView
					activeSection="home" loading={false}
					connection={{ status: 'ready', message: '', lastSuccessfulAt: '', retrying: false }}
					account={unauthenticatedAccount} soxyStatus="ready" userName="" operator={false} unreadNotices={0} feedback={null}
					onNavigate={noop} onOpenNotifications={noop} onOpenSettings={noop}
					onDismissFeedback={noop} onRetryConnection={noop} onOpenBrowserView={onOpenBrowserView}
				>
					<div>본문</div>
				</AppShellView>
			</MantineProvider>
		);
		const { rerender } = render(shell());
		expect(screen.queryByRole('button', { name: '원격 브라우저' })).toBeNull();
		rerender(shell(openBrowserView));
		fireEvent.click(screen.getByRole('button', { name: '원격 브라우저' }));
		expect(openBrowserView).toHaveBeenCalledTimes(1);
	});
});
