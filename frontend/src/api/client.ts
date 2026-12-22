import { fromJson, toJson, type JsonValue, type Message } from '@bufbuild/protobuf';
import type { GenMessage } from '@bufbuild/protobuf/codegenv2';
import { APIErrorResponseSchema, WebUISeatMapResponseSchema, type WebUISeatMapResponse } from './proto';
import type { SettingsBridge } from './desktop';
import { serverBridge, watchServerEvents } from './server';

const requestIDHeader = 'X-Request-Id';

/**
 * How answers of the server are read. A page that stays open across an update
 * meets fields it does not know yet; the rest of the answer still serves it.
 */
export const readOptions = { ignoreUnknownFields: true } as const;

type ClientLogLevel = 'info' | 'warn' | 'error';

function now(): number {
	return typeof performance !== 'undefined' && typeof performance.now === 'function' ? performance.now() : Date.now();
}

function routePath(path: string): string {
	try {
		return new URL(path, typeof window !== 'undefined' ? window.location.href : 'http://cineko.local').pathname;
	} catch {
		return path.split('?')[0] || path;
	}
}

function withRequestID(path: string, requestID: string): string {
	return `${path}${path.includes('?') ? '&' : '?'}request_id=${encodeURIComponent(requestID)}`;
}

function byteLength(value: string | undefined): number | undefined {
	if (value === undefined) return undefined;
	return typeof TextEncoder === 'function' ? new TextEncoder().encode(value).byteLength : value.length;
}

function rawError(error: unknown): string {
	if (error instanceof Error) return error.stack || error.message;
	if (typeof error === 'string') return error;
	try {
		return JSON.stringify(error);
	} catch {
		return String(error);
	}
}

export function createRequestID(): string {
	if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') return crypto.randomUUID();
	return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`;
}

/**
 * Returns a random UUID. Browsers expose crypto.randomUUID only on HTTPS and
 * localhost, and the server is also opened over plain HTTP on a LAN.
 */
export function randomID(): string {
	if (typeof crypto.randomUUID === 'function') return crypto.randomUUID();
	const bytes = crypto.getRandomValues(new Uint8Array(16));
	bytes[6] = (bytes[6] & 0x0f) | 0x40;
	bytes[8] = (bytes[8] & 0x3f) | 0x80;
	const hex = [...bytes].map((value) => value.toString(16).padStart(2, '0')).join('');
	return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

/** Emits a JSON event to the web console and sends warnings and errors to the server log. */
export function logClientEvent(
	level: ClientLogLevel,
	event: string,
	fields: Record<string, unknown> = {},
): void {
	const message = JSON.stringify({ service: 'client', event, ...fields });
	if (level === 'error') {
		console.error(message);
	} else if (level === 'warn') {
		console.warn(message);
	} else {
		console.info(message);
	}
	if (level === 'info') return;
	const { scenario = '', operation = '', expected = '', observed = '', ...details } = fields;
	const payload = JSON.stringify({
		level, event,
		scenario: String(scenario), operation: String(operation),
		expected: String(expected), observed: String(observed),
		fields: details,
	});
	if (typeof navigator !== 'undefined' && typeof navigator.sendBeacon === 'function') {
		navigator.sendBeacon(`/api/logs/client?request_id=${encodeURIComponent(createRequestID())}`, new Blob([payload], { type: 'application/json' }));
	}
}

export class APIError extends Error {
	constructor(message: string, readonly status: number, readonly diagnosticCause?: unknown) {
		super(message);
		this.name = 'APIError';
	}
}

export async function api<Response extends Message, Request extends Message = never>(
	path: string,
	responseSchema: GenMessage<Response>,
	options: RequestInit = {},
	requestSchema?: GenMessage<Request>,
	requestMessage?: Request,
): Promise<Response> {
	const headers = new Headers(options.headers);
	const requestID = headers.get(requestIDHeader) || createRequestID();
	const method = (options.method || 'GET').toUpperCase();
	const route = routePath(path);
	const started = now();
	let requestBytes: number | undefined;
	let responseBytes: number | undefined;
	let responseStatus: number | undefined;
	let requestBody: string | undefined;
	let responseBody: string | undefined;
	let attempted = false;
	try {
		if ((requestSchema === undefined) !== (requestMessage === undefined)) {
			throw new TypeError('A generated request schema and message must be provided together.');
		}
		if (options.body !== undefined) {
			throw new TypeError('API request bodies must use a generated request schema and message.');
		}
		requestBody = requestSchema === undefined || requestMessage === undefined
			? undefined
			: JSON.stringify(toJson(requestSchema, requestMessage));
		requestBytes = byteLength(requestBody);
		if (requestSchema !== undefined) {
			headers.set('Content-Type', 'application/json');
		}
		headers.set(requestIDHeader, requestID);
		logClientEvent('info', 'http.client.request.attempted', {
			request_id: requestID, method, route, path: route,
			request_bytes: requestBytes, request_body: requestBody,
		});
		attempted = true;
		const response = await fetch(path, { ...options, method, headers, body: requestBody });
		responseStatus = response.status;
		responseBody = await response.text();
		responseBytes = byteLength(responseBody);
		let value: JsonValue = {};
		if (responseBody.trim() !== '') {
			try {
				value = JSON.parse(responseBody);
			} catch (error) {
				throw new APIError(`요청 실패 (${response.status})`, response.status, error);
			}
		}
		if (!response.ok) {
			const error = fromJson(APIErrorResponseSchema, value, readOptions);
			throw new APIError(error.error?.message || `요청 실패 (${response.status})`, response.status);
		}
		const result = fromJson(responseSchema, value, readOptions);
		logClientEvent('info', 'http.client.request.completed', {
			request_id: response.headers.get(requestIDHeader) || requestID,
			method, route, path: route, status: response.status,
			duration_ms: now() - started, request_bytes: requestBytes, response_bytes: responseBytes,
		});
		return result;
	} catch (error) {
		const diagnosticError = error instanceof APIError && error.diagnosticCause !== undefined
			? error.diagnosticCause
			: error;
		logClientEvent('error', 'http.client.request.completed', {
			request_id: requestID, method, route, path: route, status: responseStatus ?? 0,
			duration_ms: now() - started, request_bytes: requestBytes, response_bytes: responseBytes,
			request_body: requestBody, response_body: responseBody,
			ok: false, phase: attempted ? 'request' : 'validation',
			error_name: error instanceof Error ? error.name : typeof error,
			error_message: error instanceof Error ? error.message : String(error),
			error: rawError(diagnosticError),
		});
		throw error;
	}
}

/** Opens one typed server-sent event stream and rejects non-ProtoJSON data. */
export function watchProtoEvent<Response extends Message>(
	path: string,
	eventType: string,
	responseSchema: GenMessage<Response>,
	onMessage: (message: Response) => void,
	onError: (error: Error) => void,
): () => void {
	const requestID = createRequestID();
	const route = routePath(path);
	const started = now();
	let responseBytes = 0;
	let completed = false;
	const finish = (status: number, error?: unknown) => {
		if (completed) return;
		completed = true;
		logClientEvent(error === undefined && status < 400 ? 'info' : 'error', 'http.client.request.completed', {
			request_id: requestID, method: 'GET', route, path: route, status,
			duration_ms: now() - started, response_bytes: responseBytes,
			error: error === undefined ? undefined : rawError(error),
		});
	};
	logClientEvent('info', 'http.client.request.attempted', {
		request_id: requestID, method: 'GET', route, path: route,
	});
	let source: EventSource;
	try {
		source = new EventSource(withRequestID(path, requestID));
	} catch (error) {
		finish(0, error);
		throw error;
	}
	source.addEventListener(eventType, (event) => {
		try {
			responseBytes += byteLength(event.data) ?? 0;
			const value = JSON.parse(event.data) as JsonValue;
			onMessage(fromJson(responseSchema, value, readOptions));
		} catch (error) {
			source.close();
			finish(200, error);
			onError(new Error('Cineko가 올바르지 않은 좌석 배치 상태를 보냈습니다.'));
		}
	});
	// The server announces a finished watch. Without this the closed stream
	// would arrive as an error and EventSource would reconnect.
	let ended = false;
	source.addEventListener(`${eventType}.end`, () => {
		ended = true;
		source.close();
		finish(200);
	});
	source.addEventListener('error', () => {
		if (ended) return;
		const error = new Error('Cineko 좌석 배치 연결이 끊어졌습니다.');
		finish(0, error);
		onError(error);
	});
	return () => {
		source.close();
		finish(200);
	};
}

/** Watches the generated seat-map response over HTTP SSE. */
export function watchSeatMap(
	auditoriumId: string,
	onMessage: (message: WebUISeatMapResponse) => void,
	onError: (error: Error) => void,
): () => void {
	return watchProtoEvent(
		`/api/catalog/seat-map:watch?auditoriumId=${encodeURIComponent(auditoriumId)}`,
		'cineko.seat-map',
		WebUISeatMapResponseSchema,
		onMessage,
		onError,
	);
}

export function isRevisionConflict(error: unknown): boolean {
	return error instanceof APIError && error.status === 409;
}

/** Returns the settings calls of the server's HTTP API. */
export function settingsBridge(): SettingsBridge {
	return serverBridge();
}

/**
 * Subscribes to stored-data changes over the server change stream: the
 * person's own data, and the catalog every person shares.
 */
export function watchDataChanged(onData: () => void, onCatalog?: () => void): (() => void) | undefined {
	if (typeof EventSource !== 'function') return undefined;
	return watchServerEvents(onCatalog ? { 'data:changed': onData, 'catalog:changed': onCatalog } : { 'data:changed': onData });
}

export function errorMessage(error: unknown): string {
	const message = error instanceof Error ? error.message : String(error);
	if (/[가-힣]/.test(message) && !/(https?:\/\/|\/v1\/|\/api\/|dial tcp|status code|HTTP \d)/i.test(message)) {
		return message;
	}
	if (error instanceof APIError) {
		if (error.status === 401) return '로그인이 만료되어 다시 로그인합니다.';
		if (error.status === 403) return '이 작업을 할 권한이 없습니다.';
		if (error.status === 409) return '다른 변경사항이 먼저 저장되었습니다. 새로고침 후 다시 시도하세요.';
		if (error.status === 429) return '요청이 많습니다. 잠시 후 다시 시도하세요.';
	}
	const normalized = message.toLowerCase();
	if (/authentication(?: is)? required|login(?: is)? required/.test(normalized)) return 'CGV 로그인이 필요합니다. 로그인 후 예매 찾기를 다시 시작하세요.';
	if (/proxy|soxy|socks/.test(normalized)) return '프록시 설정이나 연결 상태를 확인하세요.';
	if (/credential|authentication|authenticate|login|unauthorized/.test(normalized)) return '로그인에 실패했습니다. 로그인 정보를 확인하고 다시 시도하세요.';
	if (/update|release|artifact|download/.test(normalized)) return '업데이트를 완료하지 못했습니다. 네트워크 연결을 확인하세요.';
	if (/network|fetch|connect|dial|timeout/.test(normalized)) return 'Cineko 로컬 서비스에 연결할 수 없습니다. 잠시 후 다시 시도하세요.';
	return '요청을 처리하지 못했습니다. 잠시 후 다시 시도하세요.';
}
