import type { SettingsBridge } from './desktop';

/** How the booking browser reaches CGV in the server build. */
export type BookingEgress = 'soxy' | 'direct' | 'blocked';

export interface ServerInfo {
	version: string;
	bookingEgress: BookingEgress;
	/** Whether the server proxies the booking browser's screen. */
	browserView: boolean;
}

/** The server proxies noVNC here, on the same origin as the UI. */
export const browserViewPath = '/browser/';

const bookingEgressValues: ReadonlySet<string> = new Set(['soxy', 'direct', 'blocked']);

/** The server build marks its page because it has no Wails bridge to detect. */
export function isServerRuntime(): boolean {
	return typeof document !== 'undefined'
		&& document.querySelector<HTMLMetaElement>('meta[name="cineko-runtime"]')?.content === 'server';
}

/** What signing in again needs from the page; window provides it. */
export interface SignInHost {
	fetch: typeof fetch;
	sessionStorage: Pick<Storage, 'getItem' | 'setItem'>;
	location: Pick<Location, 'reload'>;
}

const signInReloadKey = 'cineko.signInReloadAt';
/** A refused sign-in must not turn into a reload loop. */
const signInReloadPause = 60_000;

/**
 * Behind the sign-in proxy of a public address, API calls of an expired
 * session answer 401; Cineko itself never does. Loading the page again signs
 * in again, without a prompt while the account is still signed in.
 */
export function installSignInRecovery(host: SignInHost, now: () => number = Date.now): void {
	if (!isServerRuntime()) return;
	const original = host.fetch.bind(host);
	host.fetch = async (input, init) => {
		const response = await original(input, init);
		if (response.status === 401) {
			const last = Number(host.sessionStorage.getItem(signInReloadKey) ?? 0);
			if (now() - last >= signInReloadPause) {
				host.sessionStorage.setItem(signInReloadKey, String(now()));
				host.location.reload();
			}
		}
		return response;
	};
}

function failureMessage(body: string, status: number): string {
	try {
		const value: unknown = JSON.parse(body);
		if (value && typeof value === 'object' && 'error' in value) {
			const failure = value.error;
			if (failure && typeof failure === 'object' && 'message' in failure && typeof failure.message === 'string' && failure.message !== '') {
				return failure.message;
			}
		}
	} catch {
		// A proxy or the access guard answered with plain text.
	}
	return `요청 실패 (${status})`;
}

async function readResponse(response: Response): Promise<string> {
	const text = await response.text();
	if (!response.ok) throw new Error(failureMessage(text, response.status));
	return text;
}

async function read(path: string): Promise<string> {
	return readResponse(await fetch(path));
}

async function save(path: string, body: string): Promise<string> {
	return readResponse(await fetch(path, { method: 'PUT', body, headers: { 'Content-Type': 'application/json' } }));
}

function decodeUserID(payload: string): string {
	const value: unknown = JSON.parse(payload);
	if (!value || typeof value !== 'object' || !('userId' in value) || typeof value.userId !== 'string' || value.userId === '') {
		throw new Error('로컬 사용자 응답이 올바르지 않습니다.');
	}
	return value.userId;
}

// One shared object: hooks keep the bridge in dependency lists.
const bridge: SettingsBridge = {
	GetUserID: async () => decodeUserID(await read('/api/server/user')),
	GetScannerSettings: () => read('/api/server/settings/scanner'),
	SaveScannerSettings: (input) => save('/api/server/settings/scanner', input),
	GetHookSettings: () => read('/api/server/settings/hooks'),
	SaveHookSettings: (input) => save('/api/server/settings/hooks', input),
};

/** Reaches the settings the desktop build binds through Wails over HTTP. */
export function serverBridge(): SettingsBridge | null {
	return isServerRuntime() ? bridge : null;
}

export async function readServerInfo(): Promise<ServerInfo> {
	const value: unknown = JSON.parse(await read('/api/server/info'));
	if (!value || typeof value !== 'object' ||
		!('version' in value) || typeof value.version !== 'string' ||
		!('bookingEgress' in value) || typeof value.bookingEgress !== 'string' || !bookingEgressValues.has(value.bookingEgress) ||
		!('browserView' in value) || typeof value.browserView !== 'boolean') {
		throw new Error('서버 상태 응답이 올바르지 않습니다.');
	}
	return { version: value.version, bookingEgress: value.bookingEgress as BookingEgress, browserView: value.browserView };
}

/** Listens to one named event on the server change stream, which reconnects by itself. */
export function watchServerEvent(name: string, callback: () => void): () => void {
	const source = new EventSource('/api/server/changes');
	source.addEventListener(name, () => callback());
	return () => source.close();
}
