import { Stack } from '@mantine/core';
import { PageHeader } from '../../components/core/PageHeader';
import type { CatalogIndex, Preset } from '../../api/proto';
import { OpeningStatsView } from '../../features/openings/ui/OpeningStatsView';
import { useOpenings } from '../../features/openings/useOpenings';

interface OpeningsPageProps {
  catalog: CatalogIndex;
  presets: Preset[];
  /** Only operators change the surveyed theaters; everyone sees the statistics. */
  operator: boolean;
}

export function OpeningsPage({ catalog, presets, operator }: OpeningsPageProps) {
  const openings = useOpenings();
  const presetAuditoriumIds = new Set(presets.map((preset) => preset.auditoriumId));
  return (
    <Stack gap="xl">
      <PageHeader title="오픈 통계" description="극장의 관마다 예매가 보통 언제, 상영일 며칠 전에 열리는지 봅니다." />
      <OpeningStatsView
        report={openings.report}
        loading={openings.loading}
        error={openings.error}
        theaters={catalog.theaters}
        presetAuditoriumIds={presetAuditoriumIds}
        onReload={() => void openings.reload()}
        onSaveSurvey={operator ? openings.saveSurvey : undefined}
      />
    </Stack>
  );
}
