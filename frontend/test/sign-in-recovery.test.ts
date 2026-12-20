import { describe, expect, it, vi } from 'vitest';
import { installSignInRecovery, type SignInHost } from '../src/api/server';

function host(status: number) {
	const stored = new Map<string, string>();
	const reload = vi.fn<() => void>();
	const fetchMock = vi.fn<typeof fetch>().mockImplementation(async () => new Response('{}', { status }));
	const value: SignInHost = {
		fetch: fetchMock,
		sessionStorage: { getItem: (key) => stored.get(key) ?? null, setItem: (key, item) => { stored.set(key, item); } },
		location: { reload },
	};
	return { value, reload, fetchMock };
}

describe('installSignInRecovery', () => {
	it('reloads once for 401 answers within the pause', async () => {
		const { value, reload, fetchMock } = host(401);
		let clock = 1_000_000;
		installSignInRecovery(value, () => clock);
		const response = await value.fetch('/api/state');
		expect(response.status).toBe(401);
		expect(fetchMock).toHaveBeenCalledWith('/api/state', undefined);
		await value.fetch('/api/state');
		expect(reload).toHaveBeenCalledTimes(1);
		clock += 60_000;
		await value.fetch('/api/state');
		expect(reload).toHaveBeenCalledTimes(2);
	});

	it('leaves other answers alone', async () => {
		const { value, reload } = host(403);
		installSignInRecovery(value);
		await value.fetch('/api/state');
		expect(reload).not.toHaveBeenCalled();
	});
});
