import { create } from '@bufbuild/protobuf';
import { randomID } from '../../api/client';
import { WebhookTargetSchema, type WebhookTarget } from '../../api/proto';

export interface HookTargetForm {
  id: string;
  name: string;
  kind: 'discord' | 'slack' | 'webhook';
  url: string;
  secret: string;
  eventKinds: string[];
  enabled: boolean;
  hasSecret?: boolean;
}

export const hookEventGroups = [
  {
    label: '예매 찾기',
    events: [
      { kind: 'monitor.completed', label: '좌석을 잡아 결제를 기다릴 때' },
      { kind: 'monitor.failed', label: '로그인이 풀리거나 일정을 못 읽어 예매 찾기가 멈췄을 때' },
    ],
  },
  {
    label: '예매',
    events: [
      { kind: 'payment.completed', label: '결제가 끝나 예매가 완료됐을 때' },
      { kind: 'payment.expired', label: '결제 대기 시간이 끝났을 때' },
      { kind: 'payment.browser_failed', label: '결제 화면이 예기치 않게 닫혔을 때' },
      { kind: 'reservation.cancelled', label: '예매 취소가 완료됐을 때' },
    ],
  },
] as const;

export const hookEventKinds = hookEventGroups.flatMap((group) => group.events.map((event) => event.kind));

/** Whether some target is told when seats are held. A target without kinds gets every event. */
export function announcesHeldSeats(targets: WebhookTarget[]): boolean {
  return targets.some((target) => target.enabled
    && (target.eventKinds.length === 0 || target.eventKinds.includes('monitor.completed')));
}

export function hookForms(settings?: WebhookTarget[]): HookTargetForm[] {
	return (settings ?? []).map((target) => ({
    id: target.id, name: target.name,
    kind: target.url.includes('discord.com') ? 'discord' : target.url.includes('slack.com') ? 'slack' : 'webhook',
    url: target.url, secret: '', eventKinds: [...target.eventKinds], enabled: target.enabled,
    hasSecret: target.hasSecret,
  }));
}

export function newHookForm(): HookTargetForm {
  return {
    id: randomID(), name: '', kind: 'discord', url: '', secret: '',
    eventKinds: [], enabled: true,
  };
}

export function hookSettingsInput(forms: HookTargetForm[]): WebhookTarget[] {
	return forms.map(({ kind: _kind, hasSecret: _hasSecret, eventKinds, ...target }) => create(WebhookTargetSchema, {
		...target,
		name: target.name.trim(),
		url: target.url.trim(),
		eventKinds: [...new Set(eventKinds)],
	}));
}

export function selectAllHookEvents(selected: boolean): string[] {
  return selected ? [] : [...hookEventKinds];
}

export function toggleHookEvent(eventKinds: string[], kind: string, selected: boolean): string[] {
  const next = selected
    ? [...eventKinds, kind]
    : eventKinds.filter((eventKind) => eventKind !== kind);
  return [...new Set(next)];
}
