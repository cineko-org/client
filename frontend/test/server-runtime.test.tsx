import { MantineProvider } from '@mantine/core';
import { act, cleanup, fireEvent, render, renderHook, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { settingsBridge, watchDataChanged } from '../src/api/client';
import type { DesktopBridge } from '../src/api/desktop';
import { readServerInfo, serverBridge } from '../src/api/server';
import { SettingsPage } from '../src/app/pages/SettingsPage';
import { cinekoTheme } from '../src/app/theme';
import { useServerRuntime } from '../src/features/application/useServerRuntime';
import { networkForm } from '../src/features/settings/model';
import { scannerUsageDescription } from '../src/features/settings/scannerModel';
import { useNetworkSettings } from '../src/features/settings/useNetworkSettings';
import { useScannerSettings } from '../src/features/settings/useScannerSettings';
import { AppShellView } from '../src/features/shell/ui/AppShellView';
import { directNetwork, unauthenticatedAccount } from '../src/stories/fixtures';

function markServerRuntime() {
	const marker = document.createElement('meta');
	marker.name = 'cineko-runtime';
	marker.content = 'server';
	document.head.append(marker);
}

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
	document.head.querySelectorAll('meta[name="cineko-runtime"]').forEach((marker) => marker.remove());
	delete window.go;
	delete window.runtime;
});

describe('server settings bridge', () => {
	it('exists only on a page the server build marked', () => {
		expect(serverBridge()).toBeNull();
		expect(settingsBridge()).toBeNull();
		markServerRuntime();
		expect(serverBridge()).not.toBeNull();
		expect(settingsBridge()).toBe(serverBridge());
	});

	it('prefers the Wails bindings when both are present', () => {
		markServerRuntime();
		const desktop = { GetUserID: vi.fn<() => Promise<string>>() } as unknown as DesktopBridge;
		window.go = { main: { DesktopApp: desktop } };
		expect(settingsBridge()).toBe(desktop);
	});

	it('reads the local user and saves Soxy settings over HTTP', async () => {
		markServerRuntime();
		const fetchMock = respond({
			'GET /api/server/user': { body: '{"userId":"user-1"}' },
			'PUT /api/server/settings/scanner': { body: scannerSettings },
		});
		const bridge = serverBridge();
		await expect(bridge?.GetUserID()).resolves.toBe('user-1');
		const input = JSON.stringify({ url: 'http://soxy.local:8080', token: 'secret' });
		await expect(bridge?.SaveScannerSettings?.(input)).resolves.toBe(scannerSettings);
		const [, init] = fetchMock.mock.calls[1];
		expect(init?.body).toBe(input);
		expect(new Headers(init?.headers).get('Content-Type')).toBe('application/json');
	});

	it('rejects with the server message, or the status when the body is not the error shape', async () => {
		markServerRuntime();
		respond({
			'PUT /api/server/settings/scanner': { status: 422, body: '{"error":{"message":"Soxy returned HTTP 401 (unauthorized)"}}' },
			'GET /api/server/settings/hooks': { status: 403, body: 'host is not allowed' },
			'GET /api/server/user': { body: '{"userId":""}' },
		});
		const bridge = serverBridge();
		await expect(bridge?.SaveScannerSettings?.('{}')).rejects.toThrow('Soxy returned HTTP 401 (unauthorized)');
		await expect(bridge?.GetHookSettings()).rejects.toThrow('요청 실패 (403)');
		await expect(bridge?.GetUserID()).rejects.toThrow('로컬 사용자 응답');
	});

	it('accepts only a complete server state', async () => {
		respond({ 'GET /api/server/info': { body: '{"version":"2.8.10","bookingEgress":"soxy","browserView":true}' } });
		await expect(readServerInfo()).resolves.toEqual({ version: '2.8.10', bookingEgress: 'soxy', browserView: true });
		respond({ 'GET /api/server/info': { body: '{"version":"2.8.10","bookingEgress":"vpn","browserView":true}' } });
		await expect(readServerInfo()).rejects.toThrow('서버 상태 응답');
	});
});

describe('stored-data change subscription', () => {
	it('uses Wails events in the desktop build', () => {
		const unsubscribe = vi.fn<() => void>();
		const eventsOn = vi.fn<(name: string, callback: () => void) => () => void>().mockReturnValue(unsubscribe);
		window.runtime = { EventsOn: eventsOn };
		const callback = vi.fn<() => void>();
		expect(watchDataChanged(callback)).toBe(unsubscribe);
		expect(eventsOn).toHaveBeenCalledWith('data:changed', callback);
	});

	it('uses the change stream in the server build and closes it on unsubscribe', () => {
		const sources: FakeEventSource[] = [];
		class FakeEventSource {
			listeners = new Map<string, () => void>();
			closed = false;
			constructor(readonly url: string) { sources.push(this); }
			addEventListener(name: string, listener: () => void) { this.listeners.set(name, listener); }
			close() { this.closed = true; }
		}
		vi.stubGlobal('EventSource', FakeEventSource);
		markServerRuntime();
		const callback = vi.fn<() => void>();
		const unsubscribe = watchDataChanged(callback);
		expect(sources[0].url).toBe('/api/server/changes');
		sources[0].listeners.get('data:changed')?.();
		expect(callback).toHaveBeenCalledTimes(1);
		unsubscribe?.();
		expect(sources[0].closed).toBe(true);
	});

	it('stays off when neither channel exists', () => {
		expect(watchDataChanged(vi.fn<() => void>())).toBeUndefined();
	});
});

describe('settings in the server build', () => {
	it('loads Soxy settings through HTTP and maps a rejected token to the 401 guidance', async () => {
		markServerRuntime();
		respond({
			'GET /api/server/settings/scanner': { body: scannerSettings },
			'PUT /api/server/settings/scanner': { status: 422, body: '{"error":{"message":"Soxy returned HTTP 401 (unauthorized)"}}' },
		});
		const { result } = renderHook(() => useScannerSettings());
		await waitFor(() => expect(result.current.state.phase).toBe('ready'));
		expect(result.current.available).toBe(true);
		expect(result.current.form.url).toBe('http://soxy.local:8080');
		await act(async () => result.current.save());
		expect(result.current.state.message).toContain('401');
	});

	it('offers no separate booking proxy', async () => {
		markServerRuntime();
		const fetchMock = respond({});
		const notify = vi.fn<() => void>();
		const { result } = renderHook(() => useNetworkSettings(true, notify));
		await act(async () => { await result.current.load(); });
		expect(result.current.bridgeAvailable).toBe(false);
		expect(result.current.loadState).toBe('unavailable');
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it('describes which CGV traffic Soxy carries for each booking policy', () => {
		expect(scannerUsageDescription()).toContain('결제에는 사용하지 않습니다');
		expect(scannerUsageDescription('soxy')).toContain('모두 사용합니다');
		expect(scannerUsageDescription('blocked')).toContain('열리지 않습니다');
		expect(scannerUsageDescription('direct')).toContain('직접 연결');
	});

	it('reports the booking policy and opens the remote browser only when the server provides one', async () => {
		markServerRuntime();
		const open = vi.fn<typeof window.open>();
		vi.stubGlobal('open', open);
		respond({ 'GET /api/server/info': { body: '{"version":"2.8.10","bookingEgress":"blocked","browserView":true}' } });
		const { result } = renderHook(() => useServerRuntime());
		expect(result.current.active).toBe(true);
		expect(result.current.openBrowserView).toBeUndefined();
		await waitFor(() => expect(result.current.bookingEgress).toBe('blocked'));
		result.current.openBrowserView?.();
		expect(open).toHaveBeenCalledWith('/browser/', 'cineko-browser-view');

		respond({ 'GET /api/server/info': { body: '{"version":"2.8.10","bookingEgress":"soxy","browserView":false}' } });
		await act(async () => { await result.current.reload(); });
		expect(result.current.bookingEgress).toBe('soxy');
		expect(result.current.openBrowserView).toBeUndefined();
	});

	it('stays inactive in the desktop build without asking the server', async () => {
		const fetchMock = respond({});
		const { result } = renderHook(() => useServerRuntime());
		await act(async () => { await result.current.reload(); });
		expect(result.current.active).toBe(false);
		expect(fetchMock).not.toHaveBeenCalled();
	});
});

const noop = () => undefined;

describe('server build screens', () => {
	const settingsPage = (serverRuntime?: Parameters<typeof SettingsPage>[0]['serverRuntime']) => (
		<MantineProvider theme={cinekoTheme}>
			<SettingsPage
				account={unauthenticatedAccount} onAuthenticate={noop}
				available settings={directNetwork} form={networkForm(directNetwork)} loadState="ready" saving={false}
				onChange={noop} onReload={noop} onSave={noop}
				hookAvailable hookForms={[]} hookLoadState="ready" hookSaving={false}
				onHookAdd={noop} onHookReload={noop} onHookChange={noop} onHookRemove={noop} onHookSave={noop}
				serverRuntime={serverRuntime}
			/>
		</MantineProvider>
	);

	it('keeps the booking proxy section in the desktop settings', () => {
		render(settingsPage());
		expect(screen.getByText('예매용 프록시')).not.toBeNull();
		expect(screen.queryByRole('button', { name: '원격 브라우저 열기' })).toBeNull();
		expect(screen.getByText(/결제에는 사용하지 않습니다/)).not.toBeNull();
	});

	it('replaces the booking proxy with the Soxy policy and the remote browser entry', () => {
		const openBrowserView = vi.fn<() => void>();
		render(settingsPage({ bookingEgress: 'soxy', onOpenBrowserView: openBrowserView, onSoxySaved: noop }));
		expect(screen.queryByText('예매용 프록시')).toBeNull();
		expect(screen.getByText(/결제에 모두 사용합니다/)).not.toBeNull();
		fireEvent.click(screen.getByRole('button', { name: '원격 브라우저 열기' }));
		expect(openBrowserView).toHaveBeenCalledTimes(1);
	});

	it('shows the remote browser action in the header only when it can open', () => {
		const openBrowserView = vi.fn<() => void>();
		const shell = (onOpenBrowserView?: () => void) => (
			<MantineProvider theme={cinekoTheme}>
				<AppShellView
					activeSection="home" loading={false}
					connection={{ status: 'ready', message: '', lastSuccessfulAt: '', retrying: false }}
					account={unauthenticatedAccount} soxyStatus="ready" unreadNotices={0} feedback={null}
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
