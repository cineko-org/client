/** One auditorium's showtimes that CGV opened together, between notBefore and firstSeen. */
export interface OpeningBatch {
  notBefore: string;
  firstSeen: string;
  dates: string[];
  movies: string[] | null;
  showtimes: number;
  /** Days from the opening to the earliest listed date. */
  leadDays: number;
}

/** When one auditorium has opened showtimes; hours and weekdays count openings in Korea time. */
export interface AuditoriumOpenings {
  auditoriumId: string;
  auditoriumName: string;
  openingCount: number;
  hours: number[];
  weekdays: number[];
  recent: OpeningBatch[] | null;
}

export interface TheaterOpenings {
  theaterId: string;
  theaterName: string;
  openingCount: number;
  auditoriums: AuditoriumOpenings[];
}

export interface OpeningReport {
  trackingSince?: string;
  /** Theaters read in full for the statistics, beside the monitored ones. */
  surveyTheaterIds: string[];
  theaters: TheaterOpenings[];
}

export const emptyOpeningReport: OpeningReport = { surveyTheaterIds: [], theaters: [] };

/** The most theaters the scanner reads in full; the server refuses more. */
export const maxSurveyTheaters = 4;

const weekdayNames = ['일', '월', '화', '수', '목', '금', '토'];

function isAuditoriumOpenings(value: unknown): value is AuditoriumOpenings {
  if (typeof value !== 'object' || value === null) return false;
  const auditorium = value as Partial<AuditoriumOpenings>;
  return typeof auditorium.auditoriumId === 'string' && typeof auditorium.openingCount === 'number'
    && Array.isArray(auditorium.hours) && auditorium.hours.length === 24
    && Array.isArray(auditorium.weekdays) && auditorium.weekdays.length === 7;
}

function isTheaterOpenings(value: unknown): value is TheaterOpenings {
  if (typeof value !== 'object' || value === null) return false;
  const theater = value as Partial<TheaterOpenings>;
  return typeof theater.theaterId === 'string' && typeof theater.openingCount === 'number'
    && Array.isArray(theater.auditoriums) && theater.auditoriums.every(isAuditoriumOpenings);
}

export function isOpeningReport(value: unknown): value is OpeningReport {
  if (typeof value !== 'object' || value === null) return false;
  const report = value as Partial<OpeningReport>;
  return Array.isArray(report.surveyTheaterIds) && report.surveyTheaterIds.every((id) => typeof id === 'string')
    && Array.isArray(report.theaters) && report.theaters.every(isTheaterOpenings);
}

/**
 * The theaters to show: those with openings in report order, then surveyed
 * theaters that have none yet. Names come from the catalog when the report
 * has none.
 */
export function shownTheaters(report: OpeningReport, theaterNames: Readonly<Record<string, string>>): TheaterOpenings[] {
  const named = (theater: TheaterOpenings) => ({ ...theater, theaterName: theater.theaterName || theaterNames[theater.theaterId] || theater.theaterId });
  const recorded = new Set(report.theaters.map((theater) => theater.theaterId));
  const waiting = report.surveyTheaterIds.filter((id) => !recorded.has(id))
    .map((theaterId) => ({ theaterId, theaterName: '', openingCount: 0, auditoriums: [] }));
  return [...report.theaters, ...waiting].map(named);
}

/** Puts the auditoriums of seat presets first and keeps the report's order otherwise. */
export function orderedAuditoriums(theater: TheaterOpenings, presetAuditoriumIds: ReadonlySet<string>): AuditoriumOpenings[] {
  const preset = theater.auditoriums.filter((auditorium) => presetAuditoriumIds.has(auditorium.auditoriumId));
  return [...preset, ...theater.auditoriums.filter((auditorium) => !presetAuditoriumIds.has(auditorium.auditoriumId))];
}

/** One line for a collapsed auditorium: when it usually opens and how far ahead. */
export function auditoriumSummary(auditorium: AuditoriumOpenings): string {
  const recent = auditorium.recent ?? [];
  return [`${auditorium.openingCount}회`, busiestHourLabel(auditorium), busiestWeekdayLabel(auditorium), recent.length ? `상영 ${medianLeadLabel(recent)}` : '-']
    .filter((part) => part !== '-').join(' · ');
}

/** Whether a survey selection differs from the saved list, order aside. */
export function surveyChanged(saved: readonly string[], chosen: readonly string[]): boolean {
  return saved.length !== chosen.length || chosen.some((id) => !saved.includes(id));
}

/** The index with the most openings, or -1 when there are none. Ties go to the earlier index. */
export function busiest(counts: readonly number[]): number {
  let best = -1;
  counts.forEach((count, index) => {
    if (count > 0 && (best < 0 || count > counts[best])) best = index;
  });
  return best;
}

export function busiestHourLabel(auditorium: AuditoriumOpenings): string {
  const hour = busiest(auditorium.hours);
  return hour < 0 ? '-' : `${hour}시대`;
}

export function busiestWeekdayLabel(auditorium: AuditoriumOpenings): string {
  const weekday = busiest(auditorium.weekdays);
  return weekday < 0 ? '-' : `${weekdayNames[weekday]}요일`;
}

/** The median lead of the listed openings, in days. */
export function medianLeadLabel(batches: readonly OpeningBatch[]): string {
  if (batches.length === 0) return '-';
  const leads = batches.map((batch) => batch.leadDays)
    // oxlint-disable-next-line unicorn/no-array-sort -- map has already made a new array.
    .sort((left, right) => left - right);
  const middle = Math.floor(leads.length / 2);
  const median = leads.length % 2 ? leads[middle] : Math.round((leads[middle - 1] + leads[middle]) / 2);
  return `${median}일 전`;
}

const clock = new Intl.DateTimeFormat('ko-KR', { timeZone: 'Asia/Seoul', hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' });
const day = new Intl.DateTimeFormat('en-CA', { timeZone: 'Asia/Seoul', year: 'numeric', month: '2-digit', day: '2-digit' });

/** A Korea-time date such as 2026-12-19 read as 12/19(토). */
export function dateLabel(date: string): string {
  const [year, month, dayOfMonth] = date.split('-').map(Number);
  if (!year || !month || !dayOfMonth) return date;
  const weekday = new Date(Date.UTC(year, month - 1, dayOfMonth)).getUTCDay();
  return `${month}/${dayOfMonth}(${weekdayNames[weekday]})`;
}

/** When the opening happened: the day of the first sighting and the window it lies in. */
export function openingTimeLabel(batch: Pick<OpeningBatch, 'notBefore' | 'firstSeen'>): string {
  const seen = new Date(batch.firstSeen);
  const after = new Date(batch.notBefore);
  return `${dateLabel(day.format(seen))} ${clock.format(after)}~${clock.format(seen)}`;
}

export function trackingSinceLabel(report: OpeningReport): string {
  if (!report.trackingSince) return '';
  const since = new Date(report.trackingSince);
  return `${dateLabel(day.format(since))} ${clock.format(since).slice(0, 5)}`;
}

export function openedDatesLabel(batch: OpeningBatch): string {
  return batch.dates.map(dateLabel).join(', ');
}

export interface CatalogTheater { id: string; region: string; name: string }

/** Catalog theaters grouped by region for the survey picker, in catalog order. */
export function theaterOptions(theaters: readonly CatalogTheater[]): { group: string; items: { value: string; label: string }[] }[] {
  const groups = new Map<string, { value: string; label: string }[]>();
  for (const theater of theaters) {
    const region = theater.region.trim() || '기타';
    groups.set(region, [...(groups.get(region) ?? []), { value: theater.id, label: theater.name }]);
  }
  return [...groups].map(([group, items]) => ({ group, items }));
}
