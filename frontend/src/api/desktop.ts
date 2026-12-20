import { fromJson, toJson, type JsonValue, type Message } from '@bufbuild/protobuf';
import type { GenMessage } from '@bufbuild/protobuf/codegenv2';

/** The person the sign-in proxy let in, as the server reports them. */
export interface SignedInUser {
	userId: string;
	/** The name to show; empty when the proxy sent none. */
	displayName: string;
	/** Whether the person may see logs and change scanner settings. */
	operator: boolean;
	/**
	 * Whether the server's development user stands in for the sign-in proxy.
	 * There is no proxy then, so nobody can sign out.
	 */
	development: boolean;
}

/** Settings calls the server answers over HTTP. */
export interface SettingsBridge {
	GetScannerSettings(): Promise<string>;
	SaveScannerSettings(input: string): Promise<string>;
	GetHookSettings(): Promise<string>;
	SaveHookSettings(input: string): Promise<string>;
	GetUser(): Promise<SignedInUser>;
}

export function decodeDesktopProto<T extends Message>(schema: GenMessage<T>, payload: string): T {
	return fromJson(schema, JSON.parse(payload) as JsonValue, { ignoreUnknownFields: false });
}

export function encodeDesktopProto<T extends Message>(schema: GenMessage<T>, message: T): string {
	return JSON.stringify(toJson(schema, message));
}

declare global {
	interface Window {
		__cinekoAppBooted?: boolean;
	}
}
