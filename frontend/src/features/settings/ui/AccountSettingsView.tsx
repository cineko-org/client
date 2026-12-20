import { Group, Stack, Text } from '@mantine/core';
import { SecondaryButton } from '../../../components/core/Actions';
import { StatusIndicator } from '../../../components/core/StatusIndicator';
import type { WebUIAccountState } from '../../../api/proto';
import { accountAuthenticated } from '../../../api/resources';
import { accountIndicatorState } from '../../../shared/application';

interface AccountSettingsViewProps {
	account: WebUIAccountState;
  onAuthenticate: () => void;
  /** Shows the booking browser that runs on the server, when the server offers its view. */
  onOpenBrowserView?: () => void;
}

export function AccountSettingsView({ account, onAuthenticate, onOpenBrowserView }: AccountSettingsViewProps) {
	const authenticated = accountAuthenticated(account);

  return (
    <Stack gap="md">
      <Group justify="space-between">
        <Stack gap={2}>
			<StatusIndicator label="CGV" state={accountIndicatorState(account)} />
          <Text size="xs" c="dimmed">
			좌석 선택과 예매를 시작하려면 브라우저에서 CGV 로그인을 직접 완료하세요.
          </Text>
          {onOpenBrowserView ? (
            <Text size="xs" c="dimmed">로그인과 결제는 서버에서 실행 중인 브라우저의 원격 화면에서 진행합니다.</Text>
          ) : null}
        </Stack>
        <Group gap="xs">
          {onOpenBrowserView ? <SecondaryButton onClick={onOpenBrowserView}>원격 브라우저 열기</SecondaryButton> : null}
		  <SecondaryButton onClick={onAuthenticate}>{authenticated ? '브라우저에서 확인' : '직접 로그인'}</SecondaryButton>
        </Group>
      </Group>
    </Stack>
  );
}
