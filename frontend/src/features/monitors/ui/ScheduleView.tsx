import { Chip, Group, Stack, Text } from '@mantine/core';
import { TimePicker } from '@mantine/dates';
import { Columns } from '../../../components/core/Columns';
import { NumberField } from '../../../components/core/Fields';
import { daysAheadLabel, maxMinDaysAhead, scheduleDescription, weekdayOptions, type MonitorForm } from '../model';

export interface ScheduleViewProps {
  form: MonitorForm;
  onChange: (form: MonitorForm) => void;
}

export function ScheduleView({ form, onChange }: ScheduleViewProps) {
  const set = (patch: Partial<MonitorForm>) => onChange({ ...form, ...patch });

  return (
    <Stack gap="lg">
      <Text size="sm" c="dimmed">예매 오픈부터 취소표까지 계속 확인합니다.</Text>

      <Stack gap="sm">
        <Stack gap={2}>
          <Text fw={600}>관람 일정</Text>
          <Text size="xs" c="dimmed">요일과 시간대는 비워 두면 전체를 뜻합니다. 신규 일정과 취소표를 기한 없이 확인합니다.</Text>
        </Stack>
        <Stack gap="xs">
          <Text size="sm" fw={500}>반복 요일</Text>
          <Chip.Group multiple value={form.weekdays} onChange={(weekdays) => set({ weekdays })}>
            <Group gap={6} wrap="wrap">
              {weekdayOptions.map((weekday) => <Chip key={weekday.value} value={weekday.value}>{weekday.label}</Chip>)}
            </Group>
          </Chip.Group>
        </Stack>
        <Text size="sm" c="dimmed">{scheduleDescription(form)}</Text>
        <NumberField
          label="예매 시작일"
          description={`오늘부터 며칠 뒤 회차부터 예매할지 정합니다. 0이면 오늘 회차도 예매합니다. 지금 설정: ${daysAheadLabel(form.minDaysAhead)}`}
          min={0}
          max={maxMinDaysAhead}
          suffix="일 뒤"
          allowDecimal={false}
          allowNegative={false}
          value={form.minDaysAhead}
          onChange={(value) => set({ minDaysAhead: typeof value === 'number' ? value : 0 })}
        />
      </Stack>

      <Stack gap="sm">
        <Stack gap={2}>
          <Text fw={600}>선호 시간대</Text>
          <Text size="xs" c="dimmed">
            비우면 모든 시간대를 확인합니다. 21:00–06:00처럼 자정을 넘기는 시간대도 설정할 수 있습니다.
          </Text>
        </Stack>
        <Columns>
          <TimePicker radius={0} label="시작" value={form.earliestTime} onChange={(earliestTime) => set({ earliestTime })} minutesStep={5} withDropdown clearable />
          <TimePicker radius={0} label="마감" value={form.latestTime} onChange={(latestTime) => set({ latestTime })} minutesStep={5} withDropdown clearable />
        </Columns>
      </Stack>
    </Stack>
  );
}
