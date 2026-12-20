import { MantineProvider } from '@mantine/core';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cinekoTheme } from '../src/app/theme';
import {
  auditoriumSummary, busiest, busiestHourLabel, busiestWeekdayLabel, dateLabel, emptyOpeningReport, isOpeningReport, medianLeadLabel,
  openedDatesLabel, openingTimeLabel, orderedAuditoriums, shownTheaters, surveyChanged, theaterOptions, trackingSinceLabel,
  type AuditoriumOpenings, type CatalogTheater, type OpeningBatch, type OpeningReport, type TheaterOpenings,
} from '../src/features/openings/model';
import { OpeningStatsView, type OpeningStatsViewProps } from '../src/features/openings/ui/OpeningStatsView';

beforeEach(() => {
  vi.stubGlobal('matchMedia', vi.fn<(query: string) => MediaQueryList>().mockImplementation((query) => ({
    matches: false, media: query, onchange: null,
    addEventListener: () => undefined, removeEventListener: () => undefined,
    addListener: () => undefined, removeListener: () => undefined,
    dispatchEvent: () => true,
  })));
  vi.stubGlobal('ResizeObserver', class {
    observe() { /* test stub */ }
    unobserve() { /* test stub */ }
    disconnect() { /* test stub */ }
  });
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function counts(length: number, values: Record<number, number>): number[] {
  return Array.from({ length }, (_, index) => values[index] ?? 0);
}

// 14:02:30–14:03:00 on Saturday 2026-12-19 in Korea.
const batch: OpeningBatch = {
  notBefore: '2026-12-19T05:02:30Z', firstSeen: '2026-12-19T05:03:00Z',
  dates: ['2027-01-02', '2027-01-03'], movies: ['듄-파트 3'], showtimes: 6, leadDays: 14,
};

function auditorium(id: string, name: string, recent: OpeningBatch[] | null, hours: Record<number, number> = {}, weekdays: Record<number, number> = {}): AuditoriumOpenings {
  return {
    auditoriumId: id, auditoriumName: name, openingCount: recent?.length ?? 0,
    hours: counts(24, hours), weekdays: counts(7, weekdays), recent,
  };
}

function theater(id: string, name: string, auditoriums: AuditoriumOpenings[]): TheaterOpenings {
  return { theaterId: id, theaterName: name, openingCount: auditoriums.reduce((sum, item) => sum + item.openingCount, 0), auditoriums };
}

const catalogTheaters: CatalogTheater[] = [
  { id: 'yongsan', region: '서울', name: '용산아이파크몰' },
  { id: 'wangsimni', region: ' 서울 ', name: '왕십리' },
  { id: 'centum', region: '부산', name: '센텀시티' },
  { id: 'nowhere', region: ' ', name: '지역 없음' },
];

function view(props: Partial<OpeningStatsViewProps>) {
  const defaults: OpeningStatsViewProps = {
    report: emptyOpeningReport, loading: false, error: '', theaters: catalogTheaters, presetAuditoriumIds: new Set(),
    onReload: () => undefined, onSaveSurvey: () => Promise.resolve({ ok: true, message: '' }),
  };
  return <MantineProvider theme={cinekoTheme} forceColorScheme="dark"><OpeningStatsView {...defaults} {...props} /></MantineProvider>;
}

function withAuditorium(value: unknown) {
  return { surveyTheaterIds: [], theaters: [{ theaterId: 'a', theaterName: 'A', openingCount: 1, auditoriums: [value] }] };
}

describe('opening statistics model', () => {
  it('accepts only reports with a full hour and weekday count per auditorium', () => {
    const imax = auditorium('imax', 'IMAX관', [batch]);
    expect(isOpeningReport(emptyOpeningReport)).toBe(true);
    expect(isOpeningReport({ surveyTheaterIds: ['yongsan'], theaters: [theater('yongsan', '용산', [imax])] })).toBe(true);
    expect(isOpeningReport(null)).toBe(false);
    expect(isOpeningReport('report')).toBe(false);
    expect(isOpeningReport({ theaters: [] })).toBe(false);
    expect(isOpeningReport({ surveyTheaterIds: [1], theaters: [] })).toBe(false);
    expect(isOpeningReport({ surveyTheaterIds: [], theaters: 'none' })).toBe(false);
    expect(isOpeningReport({ surveyTheaterIds: [], theaters: [null] })).toBe(false);
    expect(isOpeningReport({ surveyTheaterIds: [], theaters: [{ theaterId: 'a', openingCount: 1, auditoriums: 'none' }] })).toBe(false);
    expect(isOpeningReport({ surveyTheaterIds: [], theaters: [{ theaterId: 'a', openingCount: '1', auditoriums: [] }] })).toBe(false);
    expect(isOpeningReport({ surveyTheaterIds: [], theaters: [theater('a', 'A', [{ ...imax, hours: [1] }])] })).toBe(false);
    expect(isOpeningReport({ surveyTheaterIds: [], theaters: [theater('a', 'A', [{ ...imax, weekdays: 'none' } as unknown as AuditoriumOpenings])] })).toBe(false);
    expect(isOpeningReport(withAuditorium(null))).toBe(false);
    expect(isOpeningReport(withAuditorium({ auditoriumId: 'imax', openingCount: '2' }))).toBe(false);
  });

  it('shows recorded theaters first, then surveyed theaters still waiting, named from the catalog', () => {
    const report: OpeningReport = {
      surveyTheaterIds: ['wangsimni', 'yongsan', 'unknown'],
      theaters: [theater('yongsan', '', [auditorium('imax', 'IMAX관', [batch])]), theater('centum', '센텀 극장', [])],
    };
    const names = { yongsan: '용산아이파크몰', wangsimni: '왕십리' };
    expect(shownTheaters(report, names).map(({ theaterId, theaterName }) => [theaterId, theaterName])).toEqual([
      ['yongsan', '용산아이파크몰'], ['centum', '센텀 극장'], ['wangsimni', '왕십리'], ['unknown', 'unknown'],
    ]);
  });

  it('puts preset auditoriums first and keeps the rest in report order', () => {
    const yongsan = theater('yongsan', '용산', [auditorium('a', 'A', null), auditorium('b', 'B', null), auditorium('c', 'C', null)]);
    expect(orderedAuditoriums(yongsan, new Set(['c'])).map(({ auditoriumId }) => auditoriumId)).toEqual(['c', 'a', 'b']);
  });

  it('names the busiest hour and weekday and the median lead', () => {
    expect(busiest([0, 2, 2, 1])).toBe(1);
    expect(busiest([0, 0])).toBe(-1);
    const imax = auditorium('imax', 'IMAX관', [batch], { 14: 3, 10: 1 }, { 6: 2 });
    expect(busiestHourLabel(imax)).toBe('14시대');
    expect(busiestWeekdayLabel(imax)).toBe('토요일');
    expect(auditoriumSummary(imax)).toBe('1회 · 14시대 · 토요일 · 상영 14일 전');
    const quiet = auditorium('quiet', '조용한 관', null);
    expect(busiestHourLabel(quiet)).toBe('-');
    expect(busiestWeekdayLabel(quiet)).toBe('-');
    expect(auditoriumSummary(quiet)).toBe('0회');
    expect(medianLeadLabel([])).toBe('-');
    expect(medianLeadLabel([{ ...batch, leadDays: 20 }, { ...batch, leadDays: 7 }, batch])).toBe('14일 전');
    expect(medianLeadLabel([{ ...batch, leadDays: 13 }, batch])).toBe('14일 전');
  });

  it('labels dates and opening windows in Korea time', () => {
    expect(dateLabel('2027-01-02')).toBe('1/2(토)');
    expect(dateLabel('soon')).toBe('soon');
    expect(openingTimeLabel(batch)).toBe('12/19(토) 14:02:30~14:03:00');
    expect(openedDatesLabel(batch)).toBe('1/2(토), 1/3(일)');
    expect(trackingSinceLabel({ ...emptyOpeningReport, trackingSince: '2026-12-19T22:41:00Z' })).toBe('12/20(일) 07:41');
    expect(trackingSinceLabel(emptyOpeningReport)).toBe('');
  });

  it('groups catalog theaters by region and notices survey changes', () => {
    expect(theaterOptions(catalogTheaters)).toEqual([
      { group: '서울', items: [{ value: 'yongsan', label: '용산아이파크몰' }, { value: 'wangsimni', label: '왕십리' }] },
      { group: '부산', items: [{ value: 'centum', label: '센텀시티' }] },
      { group: '기타', items: [{ value: 'nowhere', label: '지역 없음' }] },
    ]);
    expect(surveyChanged(['a', 'b'], ['b', 'a'])).toBe(false);
    expect(surveyChanged(['a', 'b'], ['a'])).toBe(true);
    expect(surveyChanged(['a'], ['b'])).toBe(true);
  });
});

describe('opening statistics view', () => {
  it('shows each theater with its auditoriums and their busiest times', () => {
    const onReload = vi.fn<() => void>();
    render(view({
      report: {
        trackingSince: '2026-12-19T22:41:00Z',
        surveyTheaterIds: ['yongsan', 'wangsimni'],
        theaters: [
          theater('yongsan', '용산아이파크몰', [auditorium('16', '', [{ ...batch, movies: null }], { 9: 1 }, { 1: 1 }), auditorium('imax', 'IMAX관', [batch], { 14: 1 }, { 6: 1 })]),
          theater('centum', '', [auditorium('c-imax', 'IMAX관', [batch], { 14: 1 }, { 6: 1 })]),
        ],
      },
      error: '오픈 통계를 불러오지 못했습니다.',
      presetAuditoriumIds: new Set(['imax']),
      onReload,
    }));
    const headings = screen.getAllByRole('heading', { level: 2 }).map((heading) => heading.textContent);
    expect(headings).toEqual(['수집 극장', '용산아이파크몰', '센텀시티', '왕십리']);
    expect(screen.getByText('오픈 2회 · 전체 날짜 수집 중')).toBeTruthy();
    expect(screen.getByText('오픈 1회 · 감시 중인 날짜만')).toBeTruthy();
    expect(screen.getByText('오픈 0회 · 전체 날짜 수집 중')).toBeTruthy();
    expect(screen.getByText(/새 회차가 열리면 관별로 쌓입니다/)).toBeTruthy();
    const controls = screen.getAllByRole('button', { name: /회 ·|^16/ }).map((button) => button.textContent);
    expect(controls[0]).toContain('IMAX관');
    expect(controls[0]).toContain('프리셋');
    expect(controls[1]).toContain('16');
    expect(screen.getAllByText('1회 · 14시대 · 토요일 · 상영 14일 전')).toHaveLength(2);
    expect(screen.getAllByText('12/19(토) 14:02:30~14:03:00').length).toBeGreaterThan(0);
    expect(screen.getByText(/기록 시작: 12\/20\(일\) 07:41/)).toBeTruthy();
    expect(screen.getByText('오픈 통계를 불러오지 못했습니다.')).toBeTruthy();
    expect(screen.getAllByRole('img', { name: /시간대별 오픈 \(시\): 0시 0회/, hidden: true }).length).toBeGreaterThan(0);
    fireEvent.click(screen.getByRole('button', { name: '새로고침' }));
    expect(onReload).toHaveBeenCalledOnce();
  });

  it('explains an empty report once loading is done', () => {
    const { rerender } = render(view({ loading: true }));
    expect(screen.queryByText(/아직 기록된 오픈이 없습니다/)).toBeNull();
    rerender(view({ report: { surveyTheaterIds: [], theaters: [theater('x', 'X', [auditorium('x', 'X', null)])] } }));
    expect(screen.getAllByText('0회').length).toBeGreaterThan(0);
    rerender(view({}));
    expect(screen.getByText(/수집 극장을 고르거나 감시를 켜 두면/)).toBeTruthy();
  });

  it('saves the surveyed theaters and shows a refusal', async () => {
    const onSaveSurvey = vi.fn<(theaterIds: string[]) => Promise<{ ok: boolean; message: string }>>()
      .mockResolvedValueOnce({ ok: false, message: '수집 극장을 저장하지 못했습니다.' })
      .mockResolvedValueOnce({ ok: true, message: '' });
    render(view({ report: { surveyTheaterIds: [], theaters: [] }, onSaveSurvey }));
    const save = screen.getByRole('button', { name: '저장' });
    expect(save.hasAttribute('disabled')).toBe(true);
    fireEvent.click(screen.getByPlaceholderText('극장 검색'));
    fireEvent.click(await screen.findByRole('option', { name: '센텀시티', hidden: true }));
    expect(save.hasAttribute('disabled')).toBe(false);
    fireEvent.click(save);
    expect(await screen.findByText('수집 극장을 저장하지 못했습니다.')).toBeTruthy();
    expect(onSaveSurvey).toHaveBeenLastCalledWith(['centum']);
    fireEvent.click(save);
    await waitFor(() => expect(screen.queryByText('수집 극장을 저장하지 못했습니다.')).toBeNull());
  });

  it('shows the statistics without the survey picker to a person who may not change it', () => {
    render(view({ report: { surveyTheaterIds: [], theaters: [] }, onSaveSurvey: undefined }));
    expect(screen.queryByRole('button', { name: '저장' })).toBeNull();
    expect(screen.queryByPlaceholderText('극장 검색')).toBeNull();
    expect(screen.getByRole('button', { name: '새로고침' })).toBeTruthy();
  });
});
