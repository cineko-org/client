import { create } from '@bufbuild/protobuf';
import {
	LocalTimeSchema, MonitorSchema, MonitorStateSchema,
	MutationIdentitySchema, WebUIResourceMutationSchema,
	type Monitor, type Movie, type Preset, type Showtime, type WebUIAccountState, type WebUIResourceMutation,
} from '../../api/proto';
import { localDateText, localTimeText } from '../../api/resources';

export type MonitorStatus = 'pending' | 'running' | 'triggered' | 'booked' | 'failed' | 'stopped';

export function orderedCatalogMovies(movies: Movie[]): Movie[] {
  return [...movies];
}

export interface MonitorForm {
	revision: number;
	id: string;
  movieId: string;
  movie: string;
  presetId: string;
  seatCount: number;
  seatType: string;
  watchCancellationSeats: boolean;
  /** Showtimes listed fewer than this many days after today are not booked. */
  minDaysAhead: number;
  weekdays: string[];
  earliestTime: string;
  latestTime: string;
}

export const weekdayOptions = [
  { value: '0', label: '일' },
  { value: '1', label: '월' },
  { value: '2', label: '화' },
  { value: '3', label: '수' },
  { value: '4', label: '목' },
  { value: '5', label: '금' },
  { value: '6', label: '토' },
];

export const seatTypeOptions = [
  { value: 'standard', label: '일반석' },
  { value: 'wheelchair', label: '장애인/이동식' },
  { value: 'companion', label: '보호자석' },
  { value: 'recliner', label: '리클라이너' },
  { value: 'motion', label: '4DX/모션' },
  { value: 'prime', label: '프라임석' },
  { value: 'premium', label: '프리미엄석' },
  { value: 'couple', label: '커플석' },
  { value: 'bed', label: '침대형 좌석' },
];

export const initialMonitorForm: MonitorForm = {
	id: '', revision: 0, movieId: '', movie: '', presetId: '', weekdays: [],
  seatCount: 1, seatType: 'standard', watchCancellationSeats: true, minDaysAhead: 1,
  earliestTime: '', latestTime: '',
};

/** The contract's upper bound on Monitor.minDaysAhead. */
export const maxMinDaysAhead = 30;

export function formFromMonitor(monitor: Monitor, revision = 0): MonitorForm {
	return {
		id: monitor.id, revision, movieId: monitor.movieId, movie: monitor.movieTitle, presetId: monitor.presetId,
		seatCount: monitor.seatCount || 1, seatType: monitor.seatType || 'standard',
		watchCancellationSeats: monitor.watchCancellationSeats, minDaysAhead: monitor.minDaysAhead,
	    weekdays: monitor.targetWeekdays.map(String),
	    earliestTime: localTimeText(monitor.earliestTime), latestTime: localTimeText(monitor.latestTime),
  };
}

export function scheduleDescription(form: Pick<MonitorForm, 'weekdays'>): string {
  if (form.weekdays.length > 0) return '선택한 요일에 예매가 열릴 때까지 계속 확인합니다.';
  return '요일을 고르지 않으면 모든 요일을 확인합니다.';
}

export function monitorFormError(form: MonitorForm): string {
	if (!form.movieId || !form.presetId) return '영화와 좌석 프리셋을 선택하세요.';
  if (!Number.isInteger(form.seatCount) || form.seatCount < 1 || form.seatCount > 8) return '예매 인원은 1명부터 8명까지 입력하세요.';
  if (!form.seatType.trim()) return '좌석 타입을 선택하세요.';
  if (!Number.isInteger(form.minDaysAhead) || form.minDaysAhead < 0 || form.minDaysAhead > maxMinDaysAhead) return `예매 시작일은 0일부터 ${maxMinDaysAhead}일 뒤까지 입력하세요.`;
  return '';
}

export function monitorSaveRequest(form: MonitorForm, userId: string, commandId = ''): WebUIResourceMutation {
	const earliest = form.earliestTime ? form.earliestTime.split(':').map(Number) : [];
	const latest = form.latestTime ? form.latestTime.split(':').map(Number) : [];
	const mutation = create(MutationIdentitySchema, { commandId, expectedRevision: BigInt(form.revision) });
	const monitor = create(MonitorSchema, {
		id: form.id, userId, presetId: form.presetId, movieId: form.movieId, movieTitle: form.movie,
		seatCount: form.seatCount, seatType: form.seatType,
		watchCancellationSeats: form.watchCancellationSeats, minDaysAhead: form.minDaysAhead,
		targetWeekdays: form.weekdays.map(Number),
		earliestTime: earliest.length === 2 ? create(LocalTimeSchema, { hour: earliest[0], minute: earliest[1] }) : undefined,
		latestTime: latest.length === 2 ? create(LocalTimeSchema, { hour: latest[0], minute: latest[1] }) : undefined,
		state: create(MonitorStateSchema, { state: { case: 'pending', value: {} } }),
	});
	return create(WebUIResourceMutationSchema, {
		mutation, resource: { case: 'monitor', value: monitor },
	});
}

const koreaOffsetMs = 9 * 60 * 60 * 1000;
const dayMs = 24 * 60 * 60 * 1000;

/**
 * Counts the listed showtimes that a monitor looks at, by the rules of the
 * server. Undefined means that no showtime of the theater is known here.
 */
export function matchingShowtimes(form: MonitorForm, preset: Preset | undefined, showtimes: Showtime[], now: number): number | undefined {
  const listed = showtimes.filter((showtime) => showtime.theaterId === preset?.theaterId);
  if (listed.length === 0) return undefined;
  const firstDate = new Date(now + koreaOffsetMs + form.minDaysAhead * dayMs).toISOString().slice(0, 10);
  return listed.filter((showtime) => {
    const startsAt = Number(showtime.startsAt?.seconds ?? 0n) * 1000;
    if (startsAt <= now || showtime.movie?.id !== form.movieId || showtime.auditorium?.id !== preset?.auditoriumId) return false;
    const korea = new Date(startsAt + koreaOffsetMs).toISOString();
    const time = korea.slice(11, 16);
    // CGV lists a showtime after midnight with the day before.
    const scheduled = showtime.identity?.provider.value?.scheduleDate;
    const date = scheduled ? localDateText(scheduled) : korea.slice(0, 10);
    return (form.minDaysAhead <= 0 || date >= firstDate)
      && (form.weekdays.length === 0 || form.weekdays.includes(String(new Date(korea).getUTCDay())))
      && (!form.earliestTime || time >= form.earliestTime)
      && (!form.latestTime || time <= form.latestTime);
  }).length;
}

export interface MonitorReadiness {
  account?: WebUIAccountState;
  /** Whether some external target is told about held seats; undefined when unknown. */
  announced?: boolean;
  /** Listed showtimes that match now; undefined when unknown. */
  matching?: number;
}

/** The notice after saving a monitor, with what would keep it from succeeding. */
export function monitorSavedNotice(editing: boolean, readiness: MonitorReadiness): { message: string; warning: boolean } {
  const lines = [editing ? '예매 찾기를 수정했습니다.' : '예매 찾기를 시작했습니다.'];
  if (readiness.matching === 0) lines.push('지금 열린 회차 중에는 조건에 맞는 회차가 없습니다.');
  if (readiness.matching) lines.push(`지금 조건에 맞는 회차는 ${readiness.matching}개입니다.`);
  const known = lines.length;
  const login = readiness.account?.state.case;
  if (login === 'unauthenticated' || login === 'error') lines.push('CGV 로그인이 확인되지 않아 로그인할 때까지 예매하지 못합니다.');
  if (readiness.announced === false) lines.push('좌석을 잡아도 알려 줄 외부 알림이 없습니다. 설정에서 추가하세요.');
  return { message: lines.join(' '), warning: lines.length > known };
}

export function monitorScheduleLabel(monitor: Partial<Monitor>): string {
  const days = monitor.targetWeekdays?.length
    ? `매주 ${monitor.targetWeekdays.map((day) => weekdayOptions[day]?.label).filter(Boolean).join(' · ')}요일`
    : '모든 요일';
  const start = monitor.minDaysAhead ? ` · ${daysAheadLabel(monitor.minDaysAhead)}` : '';
  return `${days}${start} · 찾을 때까지 계속`;
}

/** Names the first date a monitor books, counted from today. */
export function daysAheadLabel(days: number): string {
  if (days <= 0) return '오늘 회차부터';
  if (days === 1) return '내일 회차부터';
  return `${days}일 뒤 회차부터`;
}

export function monitorTimeLabel(monitor: Partial<Monitor>): string {
	const earliestTime = localTimeText(monitor.earliestTime);
	const latestTime = localTimeText(monitor.latestTime);
	if (earliestTime && latestTime) return `${earliestTime}–${latestTime}`;
	if (earliestTime) return `${earliestTime} 이후`;
	if (latestTime) return `${latestTime} 이전`;
  return '모든 시간대';
}

export function monitorBookingLabel(monitor: Partial<Monitor>): string {
  const count = monitor.seatCount && monitor.seatCount > 0 ? monitor.seatCount : 1;
  const type = monitor.seatType || 'standard';
  const typeLabel = seatTypeOptions.find((option) => option.value === type)?.label ?? type;
  return `${count}명 · ${typeLabel}`;
}

export function monitorWatchLabel(monitor: Partial<Monitor>): string {
  return monitor.watchCancellationSeats ? '신규 오픈 + 취소표 감시' : '신규 오픈만 감시';
}

export function monitorStatusLabel(status: string): string {
  return ({
    pending: '감시 예약됨',
    running: '좌석 확인 중',
    triggered: '결제 확인 필요',
    payment_unknown: '결제 결과 확인 필요',
    booked: '예매 완료',
    failed: '실패',
    stopped: '중지됨',
  })[status] ?? status;
}
