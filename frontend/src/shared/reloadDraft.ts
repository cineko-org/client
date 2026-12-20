import { useEffect, useRef } from 'react';

/** The part of the tab's session storage the page keeps state in. */
export type SessionStore = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

/** The tab's session storage, or null where the browser refuses it. */
export function pageSessionStorage(): SessionStore | null {
	try {
		return window.sessionStorage;
	} catch {
		return null;
	}
}

const draftPrefix = 'cineko.draft.';
/**
 * A kept draft older than this is not restored. Signing in again takes
 * seconds, so an older one was left behind by a page that never came back to
 * its editor.
 */
export const reloadDraftLifetimeMs = 10 * 60_000;

/** Keeps value for key in the tab's session storage. */
export function keepReloadDraft(key: string, value: unknown, storage = pageSessionStorage(), now = Date.now()): void {
	try {
		storage?.setItem(draftPrefix + key, JSON.stringify({ savedAt: now, value }));
	} catch {
		// Storage is full or refused: the draft is lost with the page, as before.
	}
}

/** Returns the draft kept for key and forgets it, so it is restored once. */
export function takeReloadDraft(key: string, storage = pageSessionStorage(), now = Date.now()): unknown {
	try {
		const text = storage?.getItem(draftPrefix + key);
		storage?.removeItem(draftPrefix + key);
		if (!text) return undefined;
		const kept: unknown = JSON.parse(text);
		if (!kept || typeof kept !== 'object' || !('savedAt' in kept) || typeof kept.savedAt !== 'number' || !('value' in kept)) return undefined;
		const age = now - kept.savedAt;
		return age >= 0 && age <= reloadDraftLifetimeMs ? kept.value : undefined;
	} catch {
		return undefined;
	}
}

/**
 * Keeps what draft returns when the page unloads, as it does when an expired
 * sign-in reloads it, so the editor can restore it on the next load. An
 * undefined draft keeps nothing. Leaving the editor inside the page keeps
 * nothing either: the editor is gone before the page unloads.
 */
export function useReloadDraft(key: string, draft: () => unknown): void {
	const latest = useRef(draft);
	useEffect(() => {
		latest.current = draft;
	});
	useEffect(() => {
		const keep = () => {
			const value = latest.current();
			if (value !== undefined) keepReloadDraft(key, value);
		};
		window.addEventListener('pagehide', keep);
		return () => window.removeEventListener('pagehide', keep);
	}, [key]);
}

/**
 * Returns value shaped like template, or null when a field of template is
 * missing from value or has another type. Arrays must hold strings.
 */
export function draftMatching<T extends object>(template: T, value: unknown): T | null {
	if (!value || typeof value !== 'object' || Array.isArray(value)) return null;
	const source = value as Record<string, unknown>;
	const result: Record<string, unknown> = {};
	for (const [key, expected] of Object.entries(template)) {
		const actual = source[key];
		if (Array.isArray(expected)) {
			if (!Array.isArray(actual) || !actual.every((item) => typeof item === 'string')) return null;
			result[key] = [...actual];
		} else if (expected && typeof expected === 'object') {
			const nested = draftMatching(expected, actual);
			if (!nested) return null;
			result[key] = nested;
		} else {
			if (typeof actual !== typeof expected) return null;
			result[key] = actual;
		}
	}
	return result as T;
}
