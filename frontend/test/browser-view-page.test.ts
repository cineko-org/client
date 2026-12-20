import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// The remote view page is served by the Go server, outside this bundle.
const page = readFileSync(resolve(__dirname, '../../internal/interfaces/localserver/browser_view.html'), 'utf8');
const script = /<script>([\s\S]*)<\/script>/.exec(page)?.[1] ?? '';

function open(fetchMock: typeof fetch) {
	document.head.innerHTML = '<meta name="viewport" content="width=device-width, initial-scale=1">';
	document.body.innerHTML = '<iframe id="view"></iframe>';
	const reload = vi.fn<() => void>();
	// The page names location and fetch as globals; these stand in for them.
	// oxlint-disable-next-line no-new-func -- runs the served page script with fakes.
	new Function('location', 'fetch', script)({ reload }, fetchMock);
	const view = document.getElementById('view') as HTMLIFrameElement;
	// jsdom loads no noVNC; a blank document stands in for its page.
	const remote = document.implementation.createHTMLDocument('noVNC');
	Object.defineProperty(view, 'contentDocument', { value: remote });
	Object.defineProperty(view, 'contentWindow', { value: { MouseEvent, WheelEvent } });
	view.dispatchEvent(new Event('load'));
	const root = remote.documentElement;
	const show = async (...states: string[]) => {
		root.className = states.join(' ');
		await new Promise((done) => setTimeout(done, 0));
	};
	return { reload, show, src: view.src };
}

beforeEach(() => {
	sessionStorage.clear();
	vi.stubGlobal('matchMedia', vi.fn<(query: string) => Pick<MediaQueryList, 'matches' | 'addEventListener'>>()
		.mockReturnValue({ matches: false, addEventListener: () => undefined }));
});
afterEach(() => {
	document.body.innerHTML = '';
	vi.unstubAllGlobals();
});

describe('remote browser view page', () => {
	it('asks noVNC to connect at once', () => {
		const { src } = open(vi.fn<typeof fetch>());
		expect(src).toContain('vnc.html?autoconnect=1&reconnect=1');
	});

	it('loads again to sign in once a lost connection can be made again', async () => {
		const fetchMock = vi.fn<typeof fetch>().mockResolvedValue(new Response('', { status: 401 }));
		const { reload, show } = open(fetchMock);
		await show('noVNC_connecting');
		await show();
		expect(fetchMock).not.toHaveBeenCalled();
		await show('noVNC_connected');
		await show();
		await vi.waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
		expect(fetchMock).toHaveBeenCalledWith('/api/server/user', expect.objectContaining({ cache: 'no-store', redirect: 'manual' }));
		expect(Number(sessionStorage.getItem('cineko.browserView.reloadAt'))).toBeGreaterThan(0);
	});

	it('lets noVNC try again by itself first', async () => {
		const fetchMock = vi.fn<typeof fetch>().mockResolvedValue(new Response('{}', { status: 200 }));
		const { reload, show } = open(fetchMock);
		await show('noVNC_connected');
		await show('noVNC_reconnecting');
		await show('noVNC_connecting');
		await show('noVNC_connected');
		expect(fetchMock).not.toHaveBeenCalled();
		await show('noVNC_reconnecting');
		await show();
		await vi.waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
	});

	it('stays disconnected when the person disconnects', async () => {
		const fetchMock = vi.fn<typeof fetch>();
		const { reload, show } = open(fetchMock);
		await show('noVNC_connected');
		await show('noVNC_disconnecting');
		await show();
		await new Promise((done) => setTimeout(done, 10));
		expect(fetchMock).not.toHaveBeenCalled();
		expect(reload).not.toHaveBeenCalled();
	});

	it('waits for the server and reloads at most once a minute', async () => {
		vi.useFakeTimers({ toFake: ['setTimeout', 'Date'] });
		try {
			vi.setSystemTime(100_000);
			sessionStorage.setItem('cineko.browserView.reloadAt', String(90_000));
			const fetchMock = vi.fn<typeof fetch>()
				.mockRejectedValueOnce(new TypeError('offline'))
				.mockResolvedValue(new Response('', { status: 502 }));
			const { reload, show } = open(fetchMock);
			const showNow = async (...states: string[]) => {
				const done = show(...states);
				await vi.advanceTimersByTimeAsync(0);
				await done;
			};
			await showNow('noVNC_connected');
			await showNow();
			expect(fetchMock).toHaveBeenCalledTimes(1);
			await vi.advanceTimersByTimeAsync(4_999);
			expect(fetchMock).toHaveBeenCalledTimes(1);
			await vi.advanceTimersByTimeAsync(1);
			expect(fetchMock).toHaveBeenCalledTimes(2);
			// The last reload was 15 s ago here; the next waits for the minute.
			await vi.advanceTimersByTimeAsync(44_000);
			expect(reload).not.toHaveBeenCalled();
			await vi.advanceTimersByTimeAsync(1_000);
			expect(reload).toHaveBeenCalledTimes(1);
		} finally {
			vi.useRealTimers();
		}
	});
});
