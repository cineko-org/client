import type { Meta, StoryObj } from '@storybook/react-vite';
import { Box } from '@mantine/core';
import type { AuditoriumOpenings, CatalogTheater, OpeningBatch, OpeningReport } from '../features/openings/model';
import { OpeningStatsView } from '../features/openings/ui/OpeningStatsView';
import { noop } from './fixtures';

const meta = { title: 'Client/Opening statistics' } satisfies Meta;
export default meta;
type Story = StoryObj;
const Canvas = ({ children }: { children: React.ReactNode }) => <Box bg="dark.9" mih="100dvh" p={{ base: 16, sm: 48 }}>{children}</Box>;

const hours = (values: Record<number, number>) => Array.from({ length: 24 }, (_, hour) => values[hour] ?? 0);
const weekdays = (values: Record<number, number>) => Array.from({ length: 7 }, (_, day) => values[day] ?? 0);
const opening = (firstSeen: string, dates: string[], showtimes: number, leadDays: number, movies = ['듄-파트 3']): OpeningBatch => ({
  notBefore: new Date(Date.parse(firstSeen) - 30_000).toISOString(), firstSeen, dates, movies, showtimes, leadDays,
});
const yongsan: AuditoriumOpenings[] = [
  {
    auditoriumId: 'imax', auditoriumName: 'IMAX관', openingCount: 4,
    hours: hours({ 14: 3, 10: 1 }), weekdays: weekdays({ 1: 2, 4: 2 }),
    recent: [
      opening('2026-12-17T05:03:00Z', ['2026-12-31'], 6, 14),
      opening('2026-12-14T05:01:10Z', ['2026-12-27', '2026-12-28'], 12, 13),
      opening('2026-12-10T05:02:40Z', ['2026-12-24'], 6, 14),
      opening('2026-12-07T01:00:20Z', ['2026-12-20'], 5, 13),
    ],
  },
  {
    auditoriumId: '16', auditoriumName: '16관 (Laser)', openingCount: 2,
    hours: hours({ 9: 2 }), weekdays: weekdays({ 1: 1, 4: 1 }),
    recent: [opening('2026-12-17T00:12:00Z', ['2026-12-24'], 8, 7), opening('2026-12-14T00:15:30Z', ['2026-12-21'], 8, 7)],
  },
];
const wangsimni: AuditoriumOpenings[] = [{
  auditoriumId: 'w-imax', auditoriumName: 'IMAX관', openingCount: 3,
  hours: hours({ 11: 2, 17: 1 }), weekdays: weekdays({ 2: 2, 5: 1 }),
  recent: [
    opening('2026-12-16T02:10:00Z', ['2026-12-25', '2026-12-26'], 10, 9, ['듄-파트 3', '아바타: 불과 재']),
    opening('2026-12-12T08:05:00Z', ['2026-12-19'], 5, 7),
    opening('2026-12-09T02:20:00Z', ['2026-12-18'], 5, 9),
  ],
}];
const theaters: CatalogTheater[] = [
  { id: 'yongsan', region: '서울', name: '용산아이파크몰' },
  { id: 'wangsimni', region: '서울', name: '왕십리' },
  { id: 'yeongdeungpo', region: '서울', name: '영등포' },
  { id: 'centum', region: '부산/울산', name: '센텀시티' },
];
const report: OpeningReport = {
  trackingSince: '2026-12-06T22:41:00Z',
  surveyTheaterIds: ['yongsan', 'wangsimni', 'yeongdeungpo'],
  theaters: [
    { theaterId: 'yongsan', theaterName: '용산아이파크몰', openingCount: 6, auditoriums: yongsan },
    { theaterId: 'wangsimni', theaterName: '왕십리', openingCount: 3, auditoriums: wangsimni },
  ],
};
const save = () => Promise.resolve({ ok: true, message: '' });

export const Openings: Story = {
  render: () => (
    <Canvas>
      <OpeningStatsView report={report} loading={false} error="" theaters={theaters} presetAuditoriumIds={new Set(['imax'])} onReload={noop} onSaveSurvey={save} />
    </Canvas>
  ),
};
/** A person who is not an operator sees the statistics without the survey picker. */
export const OpeningsNonOperator: Story = {
  render: () => (
    <Canvas>
      <OpeningStatsView report={report} loading={false} error="" theaters={theaters} presetAuditoriumIds={new Set(['imax'])} onReload={noop} />
    </Canvas>
  ),
};
export const MobileOpenings: Story = {
  ...Openings,
  globals: { viewport: { value: 'phone', isRotated: false } },
};
export const NoOpeningsYet: Story = {
  render: () => (
    <Canvas>
      <OpeningStatsView report={{ surveyTheaterIds: [], theaters: [] }} loading={false} error="" theaters={theaters} presetAuditoriumIds={new Set()} onReload={noop} onSaveSurvey={save} />
    </Canvas>
  ),
};
