import { fromJson, toJson, type JsonValue, type Message } from '@bufbuild/protobuf';
import type { GenMessage } from '@bufbuild/protobuf/codegenv2';

/** Settings calls the server answers over HTTP. */
export interface SettingsBridge {
	GetScannerSettings(): Promise<string>;
	SaveScannerSettings(input: string): Promise<string>;
	GetHookSettings(): Promise<string>;
	SaveHookSettings(input: string): Promise<string>;
	GetUserID(): Promise<string>;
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
