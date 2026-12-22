import { useState } from 'react';
import { Accordion, Alert, Badge, Box, Group, SimpleGrid, Stack, Table, Text, Tooltip } from '@mantine/core';
import { PrimaryButton, SecondaryButton } from '../../../components/core/Actions';
import { MultiSelectField } from '../../../components/core/Fields';
import { Metric } from '../../../components/core/Metric';
import { EmptyState, Section } from '../../../components/core/Section';
import {
  auditoriumSummary, busiestHourLabel, busiestWeekdayLabel, maxSurveyTheaters, medianLeadLabel, openedDatesLabel, openingTimeLabel,
  orderedAuditoriums, shownTheaters, surveyChanged, theaterOptions, trackingSinceLabel,
  type AuditoriumOpenings, type CatalogTheater, type OpeningReport,
} from '../model';

export interface SurveySaveOutcome { ok: boolean; message: string }

export interface OpeningStatsViewProps {
  report: OpeningReport;
  loading: boolean;
  error: string;
  theaters: readonly CatalogTheater[];
  presetAuditoriumIds: ReadonlySet<string>;
  onReload: () => void;
  /** Absent for a person who may not change the surveyed theaters. */
  onSaveSurvey?: (theaterIds: string[]) => Promise<SurveySaveOutcome>;
}

const weekdayLabels = ['일', '월', '화', '수', '목', '금', '토'];

interface CountBarsProps {
  label: string;
  counts: readonly number[];
  names: readonly string[];
  /** Shorter names printed under the bars; names when absent. */
  axisNames?: readonly string[];
  /** Which names to print under the bars; every name is in the tooltip. */
  shownNames: (index: number) => boolean;
}

/** One bar per hour or weekday, scaled to the largest count. */
function CountBars({ label, counts, names, axisNames = names, shownNames }: CountBarsProps) {
  const largest = Math.max(1, ...counts);
  return (
    <Stack gap={6}>
      <Text size="xs" c="dimmed">{label}</Text>
      <Group gap={2} align="flex-end" wrap="nowrap" h={64} role="img" aria-label={`${label}: ${counts.map((count, index) => `${names[index]} ${count}회`).join(', ')}`}>
        {counts.map((count, index) => (
          <Tooltip key={names[index]} label={`${names[index]} · 오픈 ${count}회`} withArrow>
            <Box style={{ flex: 1, height: '100%', display: 'flex', alignItems: 'flex-end' }}>
              <Box
                w="100%"
                h={count ? `${Math.max(6, (count / largest) * 100)}%` : 1}
                bg={count ? 'cineko.5' : 'dark.4'}
                style={{ borderRadius: count ? '4px 4px 0 0' : 0 }}
              />
            </Box>
          </Tooltip>
        ))}
      </Group>
      <Group gap={2} wrap="nowrap">
        {names.map((name, index) => (
          <Text key={name} size="10px" c="dimmed" ta="center" style={{ flex: 1, minWidth: 0, whiteSpace: 'nowrap', overflow: 'visible' }}>{shownNames(index) ? axisNames[index] : ''}</Text>
        ))}
      </Group>
    </Stack>
  );
}

const hourNames = Array.from({ length: 24 }, (_, hour) => `${hour}시`);
const hourAxisNames = hourNames.map((_, hour) => String(hour));

function AuditoriumDetail({ auditorium }: { auditorium: AuditoriumOpenings }) {
  const recent = auditorium.recent ?? [];
  return (
    <Stack gap="lg">
      <SimpleGrid cols={{ base: 2, sm: 4 }} spacing="md">
        <Metric label="오픈 횟수" value={`${auditorium.openingCount}회`} detail="한 번에 열린 회차를 1회로 셉니다" color="cineko" />
        <Metric label="주로 열린 시간" value={busiestHourLabel(auditorium)} detail="한국 시간 기준" color="cineko" />
        <Metric label="주로 열린 요일" value={busiestWeekdayLabel(auditorium)} detail="오픈한 날의 요일" color="cineko" />
        <Metric label="상영일까지" value={medianLeadLabel(recent)} detail="최근 오픈의 중앙값" color="cineko" />
      </SimpleGrid>
      <SimpleGrid cols={{ base: 1, sm: 2 }} spacing="xl">
        <CountBars label="시간대별 오픈 (시)" counts={auditorium.hours} names={hourNames} axisNames={hourAxisNames} shownNames={(hour) => hour % 6 === 0} />
        <CountBars label="요일별 오픈" counts={auditorium.weekdays} names={weekdayLabels} shownNames={() => true} />
      </SimpleGrid>
      <Table.ScrollContainer minWidth={520}>
        <Table verticalSpacing="xs" fz="sm">
          <Table.Thead>
            <Table.Tr>
              <Table.Th>열린 시각</Table.Th>
              <Table.Th>열린 상영일</Table.Th>
              <Table.Th ta="right">회차</Table.Th>
              <Table.Th ta="right">상영일까지</Table.Th>
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {recent.map((batch) => (
              <Table.Tr key={`${batch.firstSeen}-${batch.dates.join()}`}>
                <Table.Td style={{ whiteSpace: 'nowrap' }}>{openingTimeLabel(batch)}</Table.Td>
                <Table.Td>{openedDatesLabel(batch)}{batch.movies?.length ? <Text span size="xs" c="dimmed"> · {batch.movies.join(', ')}</Text> : null}</Table.Td>
                <Table.Td ta="right">{batch.showtimes}</Table.Td>
                <Table.Td ta="right">{batch.leadDays}일</Table.Td>
              </Table.Tr>
            ))}
          </Table.Tbody>
        </Table>
      </Table.ScrollContainer>
    </Stack>
  );
}

interface SurveyPickerProps {
  saved: readonly string[];
  theaters: readonly CatalogTheater[];
  onSave: (theaterIds: string[]) => Promise<SurveySaveOutcome>;
}

/** Chooses the theaters read in full. Keyed by the saved list, so a saved change starts it afresh. */
function SurveyPicker({ saved, theaters, onSave }: SurveyPickerProps) {
  const [chosen, setChosen] = useState<string[]>([...saved]);
  const [saving, setSaving] = useState(false);
  const [failure, setFailure] = useState('');
  const save = async () => {
    setSaving(true);
    setFailure('');
    const outcome = await onSave(chosen);
    setSaving(false);
    if (!outcome.ok) setFailure(outcome.message);
  };
  return (
    <Section
      title="수집 극장"
      description={`고른 극장은 감시와 상관없이 모든 날짜와 관을 몇 분마다 한 번씩 읽습니다. ${maxSurveyTheaters}곳까지 고를 수 있고, 늘릴수록 CGV 요청도 늘어납니다.`}
    >
      <Stack gap="sm">
        <Group align="flex-end" gap="sm" wrap="wrap">
          <MultiSelectField
            label="극장"
            placeholder={chosen.length ? '' : '극장 검색'}
            data={theaterOptions(theaters)}
            value={chosen}
            onChange={setChosen}
            maxValues={maxSurveyTheaters}
            nothingFoundMessage="찾는 극장이 없습니다"
            style={{ flex: 1, minWidth: 260 }}
          />
          <PrimaryButton onClick={() => void save()} loading={saving} disabled={!surveyChanged(saved, chosen)}>저장</PrimaryButton>
        </Group>
        {failure ? <Alert color="red" variant="light">{failure}</Alert> : null}
      </Stack>
    </Section>
  );
}

export function OpeningStatsView({ report, loading, error, theaters, presetAuditoriumIds, onReload, onSaveSurvey }: OpeningStatsViewProps) {
  const theaterNames = Object.fromEntries(theaters.map((theater) => [theater.id, theater.name]));
  const shown = shownTheaters(report, theaterNames);
  const surveyed = new Set(report.surveyTheaterIds);
  const since = trackingSinceLabel(report);
  return (
    <Stack gap="lg">
      <Group justify="space-between" align="flex-start" wrap="wrap" gap="sm">
        <Text size="sm" c="dimmed" maw={720}>
          새 회차가 처음 보인 시각과 그 직전 확인 시각을 모아, 극장의 관마다 예매가 보통 언제 열리는지 보여 줍니다. 수집 극장은 모든 날짜를 몇 분 간격으로,
          감시 중인 날짜는 15~30초 간격으로 읽고, 열린 시각을 15분 안으로 좁힐 수 있는 오픈만 셉니다.{since ? ` 기록 시작: ${since}.` : ''}
        </Text>
        <SecondaryButton size="xs" onClick={onReload} loading={loading}>새로고침</SecondaryButton>
      </Group>
      {error ? <Alert color="red" variant="light">{error}</Alert> : null}
      {onSaveSurvey ? <SurveyPicker key={report.surveyTheaterIds.join()} saved={report.surveyTheaterIds} theaters={theaters} onSave={onSaveSurvey} /> : null}
      {shown.length === 0 && !loading
        ? <EmptyState>아직 기록된 오픈이 없습니다. 수집 극장을 고르거나 감시를 켜 두면 새 회차가 열릴 때마다 여기에 쌓입니다.</EmptyState>
        : shown.map((theater) => (
          <Section
            key={theater.theaterId}
            title={theater.theaterName}
            description={`오픈 ${theater.openingCount}회 · ${surveyed.has(theater.theaterId) ? '전체 날짜 수집 중' : '감시 중인 날짜만'}`}
          >
            {theater.auditoriums.length === 0
              ? <Text size="sm" c="dimmed">아직 기록된 오픈이 없습니다. 새 회차가 열리면 관별로 쌓입니다.</Text>
              : (
                <Accordion multiple variant="separated" radius={0}>
                  {orderedAuditoriums(theater, presetAuditoriumIds).map((auditorium) => (
                    <Accordion.Item key={auditorium.auditoriumId} value={auditorium.auditoriumId}>
                      <Accordion.Control>
                        <Group gap="xs" wrap="wrap">
                          <Text fw={600}>{auditorium.auditoriumName || auditorium.auditoriumId}</Text>
                          {presetAuditoriumIds.has(auditorium.auditoriumId) ? <Badge size="sm" variant="light">프리셋</Badge> : null}
                          <Text size="sm" c="dimmed">{auditoriumSummary(auditorium)}</Text>
                        </Group>
                      </Accordion.Control>
                      <Accordion.Panel><AuditoriumDetail auditorium={auditorium} /></Accordion.Panel>
                    </Accordion.Item>
                  ))}
                </Accordion>
              )}
          </Section>
        ))}
    </Stack>
  );
}
