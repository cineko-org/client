import { create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';
import {
	AuditoriumSchema, CgvShowtimeIdentitySchema, LocalDateSchema, LocalTimeSchema, MonitorPaymentUnknownSchema, MonitorPendingSchema, MonitorSchema, MonitorStateSchema, MonitorTriggeredSchema,
	MovieSchema, PresetSchema,
	ReservationBookedSchema, ReservationCancelledSchema, ReservationPreparedSchema, ReservationSchema, SeatPreferenceSchema, ShowtimeIdentitySchema, ShowtimeSchema, TheaterSchema, WebUIAccountStateSchema, WebhookTargetSchema,
	type Theater,
} from '../src/api/proto';
import { canSignOut, emptyAppState, unknownUser, userDisplayName } from '../src/features/application/model';
import {
	daysAheadLabel, formFromMonitor, initialMonitorForm, matchingShowtimes, monitorFormError, monitorSavedNotice,
	monitorBookingLabel, monitorScheduleLabel, monitorTimeLabel, monitorSaveRequest, monitorStatusLabel,
	monitorWatchLabel,
	scheduleDescription, weekdayOptions, orderedCatalogMovies,
} from '../src/features/monitors/model';
import { moviePosterSource } from '../src/features/monitors/ui/MoviePicker';
import {
	markNoticesRead, monitorTransitionMessage, prependNotice, reservationTransitionMessage,
	unreadNoticeCount, type Notice,
} from '../src/features/notifications/model';
import {
		catalogRegions, catalogTheaters, formFromPreset, initialPresetForm,
	presetSaveRequest, presetSummary, seatPresentation,
} from '../src/features/presets/model';
import { announcesHeldSeats, hookForms, hookSettingsInput, selectAllHookEvents, toggleHookEvent } from '../src/features/settings/hookModel';
import { reservationPhase, reservationReference, reservationStatusColor, reservationStatusLabel } from '../src/features/reservations/model';
import { monitorStatus } from '../src/api/resources';

const time = (value: string) => {
	const [hour, minute] = value.split(':').map(Number);
	return create(LocalTimeSchema, { hour, minute });
};
const monitorWithStatus = (status: 'pending' | 'running' | 'triggered' | 'booked' | 'failed' | 'stopped', movieTitle = '오디세이') => create(MonitorSchema, {
	id: 'monitor', movieId: 'movie', movieTitle, userId: 'user', presetId: 'preset', seatCount: 1, seatType: 'standard', targetWeekdays: [],
	state: create(MonitorStateSchema, { state: { case: status, value: status === 'failed' ? { reason: '' } : {} } }),
});
const reservationWithStatus = (status: 'booked' | 'cancelled') => create(ReservationSchema, {
	id: 'reservation', userId: 'user', monitorId: 'monitor', bookingNumber: status === 'booked' ? '1234' : '',
	state: status === 'booked'
		? { case: 'booked', value: create(ReservationBookedSchema) }
		: { case: 'cancelled', value: create(ReservationCancelledSchema) },
});

describe('application view model', () => {
	it('provides an empty protobuf state', () => {
		expect(emptyAppState).toMatchObject({ userId: '', resources: [] });
		expect(emptyAppState.catalog?.movies).toEqual([]);
	});

	it('names the signed-in person, falling back to the subject', () => {
		expect(unknownUser).toEqual({ userId: '', displayName: '', operator: false, development: false });
		expect(userDisplayName({ userId: 'sub-1', displayName: ' 김운영 ', operator: false, development: false })).toBe('김운영');
		expect(userDisplayName({ userId: 'sub-1', displayName: '  ', operator: true, development: false })).toBe('sub-1');
		expect(userDisplayName(unknownUser)).toBe('');
	});

	it('offers sign-out only to a person the sign-in proxy signed in', () => {
		expect(canSignOut({ userId: 'sub-1', displayName: '', operator: false, development: false })).toBe(true);
		expect(canSignOut({ userId: 'local-dev', displayName: '', operator: true, development: true })).toBe(false);
		expect(canSignOut(unknownUser)).toBe(false);
	});
});

describe('monitor model', () => {
	it('uses only the local poster cache route and rejects provider URLs', () => {
		const movie = create(MovieSchema, {
			id: `movie_${'a'.repeat(32)}`,
			title: '긴 영화 제목',
			posterUrl: `/v1/catalog/posters/movie_${'a'.repeat(32)}?v=${'b'.repeat(64)}`,
		});
		expect(moviePosterSource(movie)).toBe(`/api/catalog/posters/movie_${'a'.repeat(32)}?v=${'b'.repeat(64)}`);
		movie.posterUrl = 'https://cdn.cgv.co.kr/poster.jpg';
		expect(moviePosterSource(movie)).toBe('');
	});

	it('exposes every weekday', () => {
		expect(weekdayOptions).toHaveLength(7);
	});

	it.each([
		[{ ...initialMonitorForm }, '요일을 고르지 않으면 모든 요일을 확인합니다.'],
		[{ ...initialMonitorForm, weekdays: ['1'] }, '선택한 요일에 예매가 열릴 때까지 계속 확인합니다.'],
	])('describes schedule %#', (form, expected) => expect(scheduleDescription(form)).toBe(expected));

	it('validates required monitor selections', () => {
		expect(monitorFormError(initialMonitorForm)).toBe('영화와 좌석 프리셋을 선택하세요.');
		const selected = { ...initialMonitorForm, movieId: 'movie', movie: '영화', presetId: 'preset' };
		expect(monitorFormError({ ...selected, seatCount: 0 })).toBe('예매 인원은 1명부터 8명까지 입력하세요.');
		expect(monitorFormError({ ...selected, seatType: '' })).toBe('좌석 타입을 선택하세요.');
		// No weekday means every weekday, the same way an empty time range means all day.
		expect(monitorFormError(selected)).toBe('');
		expect(monitorFormError({ ...selected, weekdays: ['1'] })).toBe('');
		expect(monitorFormError({ ...selected, minDaysAhead: 0 })).toBe('');
		expect(monitorFormError({ ...selected, minDaysAhead: 30 })).toBe('');
		for (const minDaysAhead of [-1, 31, 1.5]) {
			expect(monitorFormError({ ...selected, minDaysAhead })).toBe('예매 시작일은 0일부터 30일 뒤까지 입력하세요.');
		}
	});

	it('maps the editor form to the protobuf resource mutation', () => {
		const form = {
			...initialMonitorForm, id: 'monitor', movieId: 'movie', movie: '영화', presetId: 'preset',
			weekdays: ['1', '6'],
		};
		const mutation = monitorSaveRequest(form, 'user');
		expect(mutation.resource.case).toBe('monitor');
		if (mutation.resource.case !== 'monitor') return;
		expect(mutation.resource.value).toMatchObject({
			id: 'monitor', userId: 'user', movieId: 'movie', seatCount: 1, seatType: 'standard',
			watchCancellationSeats: true, targetWeekdays: [1, 6], minDaysAhead: 1,
		});
	});

	it('keeps explicit monitor time windows in the protobuf mutation', () => {
		const form = {
			...initialMonitorForm, movieId: 'movie', movie: '영화', presetId: 'preset', weekdays: ['1'],
			earliestTime: '18:00', latestTime: '22:30',
		};
		const mutation = monitorSaveRequest(form, 'user');
		if (mutation.resource.case !== 'monitor') throw new Error('expected monitor resource');
		expect(mutation.resource.value.earliestTime).toMatchObject({ hour: 18, minute: 0 });
		expect(mutation.resource.value.latestTime).toMatchObject({ hour: 22, minute: 30 });
	});

	it('labels monitor schedules and time windows', () => {
		expect(monitorScheduleLabel({})).toBe('모든 요일 · 찾을 때까지 계속');
		expect(monitorScheduleLabel({ targetWeekdays: [1, 6] })).toBe('매주 월 · 토요일 · 찾을 때까지 계속');
		expect(monitorScheduleLabel({ targetWeekdays: [8] })).toBe('매주 요일 · 찾을 때까지 계속');
		expect(monitorScheduleLabel({ targetWeekdays: [6], minDaysAhead: 1 })).toBe('매주 토요일 · 내일 회차부터 · 찾을 때까지 계속');
		expect(monitorScheduleLabel({ minDaysAhead: 3 })).toBe('모든 요일 · 3일 뒤 회차부터 · 찾을 때까지 계속');
		expect(daysAheadLabel(0)).toBe('오늘 회차부터');
		expect(monitorTimeLabel({ earliestTime: time('18:00'), latestTime: time('22:00') })).toBe('18:00–22:00');
		expect(monitorTimeLabel({ earliestTime: time('18:00') })).toBe('18:00 이후');
		expect(monitorTimeLabel({ latestTime: time('22:00') })).toBe('22:00 이전');
		expect(monitorTimeLabel({})).toBe('모든 시간대');
		expect(monitorBookingLabel({ seatCount: 2, seatType: 'recliner' })).toBe('2명 · 리클라이너');
		expect(monitorBookingLabel({})).toBe('1명 · 일반석');
		expect(monitorBookingLabel({ seatCount: 0, seatType: 'balcony' })).toBe('1명 · balcony');
		expect(monitorWatchLabel({ watchCancellationSeats: true })).toBe('신규 오픈 + 취소표 감시');
		expect(monitorWatchLabel({ watchCancellationSeats: false })).toBe('신규 오픈만 감시');
	expect(['pending', 'running', 'triggered', 'payment_unknown', 'booked', 'failed', 'stopped'].map((status) => monitorStatusLabel(status))).toEqual([
   '감시 예약됨', '좌석 확인 중', '결제 확인 필요', '결제 결과 확인 필요', '예매 완료', '실패', '중지됨',
		]);
		const stored = create(MonitorSchema, {
			id: 'monitor', movieId: 'movie', movieTitle: '영화', presetId: 'preset', userId: 'user', seatCount: 2, seatType: 'recliner',
			watchCancellationSeats: true, minDaysAhead: 2,
			targetWeekdays: [1],
			earliestTime: time('18:00'), latestTime: time('22:00'),
		});
		expect(formFromMonitor(stored)).toMatchObject({ id: 'monitor', movieId: 'movie', seatCount: 2, seatType: 'recliner', watchCancellationSeats: true, minDaysAhead: 2, weekdays: ['1'] });
		expect(formFromMonitor(create(MonitorSchema))).toMatchObject({ seatCount: 1, seatType: 'standard', watchCancellationSeats: false, minDaysAhead: 0 });
		expect(monitorStatusLabel('unknown')).toBe('unknown');
	});

	it('keeps the provider movie order', () => {
		const movies = [create(MovieSchema, { id: 'first', title: '가' }), create(MovieSchema, { id: 'second', title: '나' })];
		const ordered = orderedCatalogMovies(movies);
		expect(ordered.map((movie) => movie.id)).toEqual(['first', 'second']);
		expect(ordered).not.toBe(movies);
	});
});

describe('notification model', () => {
	const oldNotice: Notice = { id: 'old', message: 'old', tone: 'info', createdAt: '2026-08-10', read: true };
	it('bounds, counts, reads, and clears notification state', () => {
		const values = prependNotice([oldNotice], { id: 'new', message: 'new', tone: 'success', createdAt: '2026-08-10' }, 2);
		expect(values.map((item) => item.id)).toEqual(['new', 'old']);
		expect(unreadNoticeCount(values)).toBe(1);
		expect(unreadNoticeCount(markNoticesRead(values))).toBe(0);
		expect(prependNotice([], { id: 'new', message: 'new', tone: 'info', createdAt: '' }, 0)).toEqual([]);
	});
	it('reports only important monitor and reservation transitions', () => {
		expect(monitorTransitionMessage(undefined, monitorWithStatus('booked'))).toBe('');
		expect(monitorTransitionMessage('running', monitorWithStatus('triggered'))).toBe('오디세이 예매 화면이 준비되었습니다. 결제를 확인하세요.');
		expect(monitorTransitionMessage('running', monitorWithStatus('booked', ''))).toBe('영화 예매가 완료되었습니다.');
		expect(monitorTransitionMessage('running', monitorWithStatus('stopped'))).toBe('오디세이 예매 찾기가 중지되었습니다.');
		expect(monitorTransitionMessage('running', monitorWithStatus('failed'))).toBe('');
		expect(monitorTransitionMessage('booked', monitorWithStatus('booked'))).toBe('');
		expect(reservationTransitionMessage('booked', reservationWithStatus('cancelled'))).toBe('예매가 취소되었습니다.');
		expect(reservationTransitionMessage(undefined, reservationWithStatus('cancelled'))).toBe('');
		expect(reservationTransitionMessage('booked', reservationWithStatus('booked'))).toBe('');
	});
});

	describe('preset model', () => {
	const preset = create(PresetSchema, {
		id: 'preset', name: '중앙',
		seatPreference: create(SeatPreferenceSchema, { explicitSeats: ['H10', 'H11'] }),
	});
	it('maps stored preset state into a seat-selection form', () => {
		expect(formFromPreset(preset)).toEqual({ id: 'preset', revision: 0, name: '중앙' });
		expect(initialPresetForm).toEqual({ id: '', revision: 0, name: '' });
	});
	it('renders future provider seat types with the unknown fallback', () => {
		expect(seatPresentation('future-provider-seat')).toEqual(seatPresentation('unknown'));
	});
	it('builds selectable regions and theaters from normalized catalog names', () => {
		const theaters: Theater[] = [
			create(TheaterSchema, { region: ' 부산 ', name: ' 센텀시티 ' }), create(TheaterSchema, { region: '서울', name: '여의도' }),
			create(TheaterSchema, { region: '서울', name: '용산아이파크몰' }), create(TheaterSchema, { region: '서울', name: '여의도' }),
			create(TheaterSchema, { region: ' ', name: '무시' }),
		];
		expect(catalogRegions(theaters)).toEqual(['부산', '서울']);
		expect(catalogTheaters(theaters, '서울')).toEqual(['여의도', '용산아이파크몰']);
		expect(catalogTheaters(theaters, '')).toEqual([]);
	});
	it('summarizes selected or automatic candidate seats', () => {
		expect(presetSummary(preset)).toBe('선택 좌석 · H10 · H11');
		const automatic = create(PresetSchema, { ...preset, seatPreference: create(SeatPreferenceSchema, { ...preset.seatPreference, explicitSeats: [] }) });
		expect(presetSummary(automatic)).toBe('전체 좌석에서 자동 선택');
		expect(presetSummary(create(PresetSchema, { id: 'empty', name: '빈 프리셋' }))).toBe('전체 좌석에서 자동 선택');
		const many = create(PresetSchema, { ...preset, seatPreference: create(SeatPreferenceSchema, { ...preset.seatPreference, explicitSeats: Array.from({ length: 42 }, (_, index) => `J${index + 1}`) }) });
		expect(presetSummary(many)).toBe('선택 좌석 42석 · J1 · J2 · J3 · J4 · J5 · J6 · J7 · J8 외 34석');
	});
	it('maps the editor form to a protobuf mutation without sharing mutable seats', () => {
		const seats = ['H10', 'H11'];
		const request = presetSaveRequest(formFromPreset(preset), 'user', 'theater', 'auditorium', seats, 'command-preset');
		seats.push('H12');
		expect(request.mutation?.commandId).toBe('command-preset');
		expect(request.resource.case).toBe('preset');
		if (request.resource.case !== 'preset') return;
		expect(request.resource.value).toMatchObject({ id: 'preset', userId: 'user', name: '중앙', theaterId: 'theater', auditoriumId: 'auditorium' });
		expect(request.resource.value.seatPreference?.explicitSeats).toEqual(['H10', 'H11']);
		expect(request.resource.value.seatPreference?.preferredRows).toEqual([]);
		expect(request.resource.value.seatPreference?.preferredTypes).toEqual([]);
		expect(request.resource.value.seatPreference?.together).toBe(false);
	});
});

const showtime = (startsAt: string, options: { movie?: string; auditorium?: string; theater?: string; scheduled?: [number, number, number] } = {}) => create(ShowtimeSchema, {
	theaterId: options.theater ?? 'theater', movie: create(MovieSchema, { id: options.movie ?? 'movie' }),
	auditorium: create(AuditoriumSchema, { id: options.auditorium ?? 'imax' }),
	startsAt: { seconds: BigInt(Date.parse(startsAt) / 1000) },
	identity: options.scheduled && create(ShowtimeIdentitySchema, { provider: { case: 'cgv', value: create(CgvShowtimeIdentitySchema, {
		scheduleDate: create(LocalDateSchema, { year: options.scheduled[0], month: options.scheduled[1], day: options.scheduled[2] }),
	}) } }),
});
const accountIn = (state: 'authenticated' | 'unauthenticated' | 'error' | 'checking') => create(WebUIAccountStateSchema, { state: { case: state, value: {} } });
const targetWith = (enabled: boolean, eventKinds: string[]) => create(WebhookTargetSchema, { enabled, eventKinds });

describe('monitor save notice', () => {
	// Tuesday 2026-12-22 12:00 in Korea.
	const now = Date.parse('2026-12-22T12:00:00+09:00');
	const preset = create(PresetSchema, { id: 'preset', theaterId: 'theater', auditoriumId: 'imax' });
	const form = { ...initialMonitorForm, movieId: 'movie', presetId: 'preset' };

	it('counts the listed showtimes the server would look at', () => {
		const showtimes = [
			showtime('2026-12-22T09:00:00+09:00'),
			showtime('2026-12-22T20:00:00+09:00'),
			showtime('2026-12-23T00:30:00+09:00', { scheduled: [2026, 12, 22] }),
			showtime('2026-12-23T09:00:00+09:00'),
			showtime('2026-12-26T19:00:00+09:00', { scheduled: [2026, 12, 26] }),
			showtime('2026-12-26T19:00:00+09:00', { movie: 'other' }),
			showtime('2026-12-26T19:00:00+09:00', { auditorium: 'second' }),
			create(ShowtimeSchema, { theaterId: 'theater' }),
		];
		expect(matchingShowtimes(form, preset, showtimes, now)).toBe(2);
		expect(matchingShowtimes({ ...form, minDaysAhead: 0 }, preset, showtimes, now)).toBe(4);
		expect(matchingShowtimes({ ...form, weekdays: ['6'] }, preset, showtimes, now)).toBe(1);
		expect(matchingShowtimes({ ...form, earliestTime: '10:00' }, preset, showtimes, now)).toBe(1);
		expect(matchingShowtimes({ ...form, latestTime: '10:00' }, preset, showtimes, now)).toBe(1);
	});

	it('does not count a theater whose schedule is not here', () => {
		expect(matchingShowtimes(form, preset, [showtime('2026-12-26T19:00:00+09:00', { theater: 'other' })], now)).toBeUndefined();
		expect(matchingShowtimes(form, undefined, [showtime('2026-12-26T19:00:00+09:00')], now)).toBeUndefined();
	});

	it('warns about a missing login and a missing notification target', () => {
		expect(monitorSavedNotice(false, {})).toEqual({ message: '예매 찾기를 시작했습니다.', warning: false });
		expect(monitorSavedNotice(true, { account: accountIn('authenticated'), announced: true, matching: 3 }))
			.toEqual({ message: '예매 찾기를 수정했습니다. 지금 조건에 맞는 회차는 3개입니다.', warning: false });
		expect(monitorSavedNotice(false, { account: accountIn('checking'), matching: 0 }))
			.toEqual({ message: '예매 찾기를 시작했습니다. 지금 열린 회차 중에는 조건에 맞는 회차가 없습니다.', warning: false });
		for (const state of ['unauthenticated', 'error'] as const) {
			expect(monitorSavedNotice(false, { account: accountIn(state) }))
				.toEqual({ message: '예매 찾기를 시작했습니다. CGV 로그인이 확인되지 않아 로그인할 때까지 예매하지 못합니다.', warning: true });
		}
		expect(monitorSavedNotice(false, { announced: false }))
			.toEqual({ message: '예매 찾기를 시작했습니다. 좌석을 잡아도 알려 줄 외부 알림이 없습니다. 설정에서 추가하세요.', warning: true });
	});
});

describe('hook settings model', () => {
	it('knows whether some target is told about held seats', () => {
		expect(announcesHeldSeats([])).toBe(false);
		expect(announcesHeldSeats([targetWith(false, []), targetWith(true, ['monitor.failed'])])).toBe(false);
		expect(announcesHeldSeats([targetWith(true, [])])).toBe(true);
		expect(announcesHeldSeats([targetWith(true, ['monitor.completed'])])).toBe(true);
	});

	it('maps hook secrets and filters without exposing stored values', () => {
		const forms = hookForms([create(WebhookTargetSchema, {
			id: 'one', name: 'Discord', url: 'https://discord.com/api/webhooks/1/token', secret: '', hasSecret: true, eventKinds: ['monitor.completed'], enabled: true,
		})]);
		expect(forms[0]).toMatchObject({ id: 'one', secret: '', eventKinds: ['monitor.completed'], hasSecret: true, kind: 'discord' });
		const targets = hookSettingsInput([{ ...forms[0], name: ' Discord ', url: ' https://discord.com/api/webhooks/1/token ', eventKinds: ['monitor.completed', 'reservation.cancelled', 'monitor.completed'] }]);
		expect(targets[0]).toMatchObject({ name: 'Discord', url: 'https://discord.com/api/webhooks/1/token', eventKinds: ['monitor.completed', 'reservation.cancelled'], secret: '' });
		expect(selectAllHookEvents(true)).toEqual([]);
		expect(selectAllHookEvents(false)).toEqual(['monitor.completed', 'monitor.failed', 'payment.completed', 'payment.expired', 'payment.browser_failed', 'reservation.cancelled']);
		expect(toggleHookEvent(['monitor.completed'], 'monitor.failed', true)).toEqual(['monitor.completed', 'monitor.failed']);
		expect(toggleHookEvent(['monitor.completed', 'monitor.failed'], 'monitor.completed', false)).toEqual(['monitor.failed']);
	});
});

const monitorHolding = (state: 'triggered' | 'paymentUnknown' | 'pending', reservationId = 'r') => create(MonitorSchema, {
	id: 'm', reservationId,
	state: create(MonitorStateSchema, {
		state: state === 'triggered' ? { case: 'triggered', value: create(MonitorTriggeredSchema) }
			: state === 'paymentUnknown' ? { case: 'paymentUnknown', value: create(MonitorPaymentUnknownSchema) }
			: { case: 'pending', value: create(MonitorPendingSchema) },
	}),
});

describe('reservation model', () => {
	it('labels known phases and preserves unknown ones', () => {
		expect(['awaitingPayment', 'paymentUnknown', 'unpaid', 'booked', 'cancelled', 'cancellationCommitting', 'cancellationUnknown', 'custom'].map(reservationStatusLabel))
			.toEqual(['결제 대기', '결제 결과 확인 필요', '결제 없이 종료', '예약 완료', '취소 완료', '취소 처리 중', '취소 결과 확인 필요', 'custom']);
		expect(reservationReference('booked', '1234-5678')).toBe('1234-5678');
		expect(reservationReference('booked', '')).toBe('예매 번호와 취소는 CGV 예매 내역에서 확인하세요.');
		expect(reservationReference('awaitingPayment', '')).toBe('CGV가 좌석을 약 5분만 잡아 둡니다. 결제 화면에서 결제를 마치세요.');
		expect(reservationReference('paymentUnknown', '')).toBe('CGV 예매 내역에서 결제 여부를 확인하세요.');
		expect(reservationReference('unpaid', '')).toBe('좌석 선점이 풀렸습니다.');
		expect(reservationReference('cancellationCommitting', '')).toBe('취소 처리를 확인하는 중');
		expect(reservationReference('cancellationUnknown', '')).toBe('CGV 취소 내역 확인 필요');
		expect(reservationReference('custom', '')).toBe('예매번호 없음');
		expect(['booked', 'awaitingPayment', 'paymentUnknown', 'cancelled', 'unpaid'].map(reservationStatusColor))
			.toEqual(['green', 'orange', 'orange', 'yellow', 'gray']);
	});

	it('tells an open payment window from a seat hold that has ended', () => {
		const hold = create(ReservationSchema, { id: 'r', monitorId: 'm', state: { case: 'prepared', value: create(ReservationPreparedSchema) } });
		expect(reservationPhase(hold, [monitorHolding('triggered')])).toBe('awaitingPayment');
		expect(reservationPhase(hold, [monitorHolding('paymentUnknown')])).toBe('paymentUnknown');
		// The monitor went back to watching, or holds seats for a later reservation.
		expect(reservationPhase(hold, [monitorHolding('pending', '')])).toBe('unpaid');
		expect(reservationPhase(hold, [monitorHolding('triggered', 'later')])).toBe('unpaid');
		expect(reservationPhase(hold, [])).toBe('unpaid');
		expect(reservationPhase(create(ReservationSchema, { id: 'r', state: { case: 'booked', value: create(ReservationBookedSchema) } }), [monitorHolding('triggered')])).toBe('booked');
		expect(monitorStatus(monitorHolding('paymentUnknown'))).toBe('payment_unknown');
		expect(monitorStatus(create(MonitorSchema, {}))).toBe('pending');
	});
});
