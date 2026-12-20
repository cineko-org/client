import { Divider, Stack } from '@mantine/core';
import { PageHeader } from '../../components/core/PageHeader';
import { AccountSettingsView } from '../../features/settings/ui/AccountSettingsView';
import { HookSettingsView } from '../../features/settings/ui/HookSettingsView';
import { ScannerSettingsView } from '../../features/settings/ui/ScannerSettingsView';
import { useScannerSettings } from '../../features/settings/useScannerSettings';
import type { HookTargetForm } from '../../features/settings/hookModel';
import type { SettingsLoadState } from '../../features/settings/model';
import type { WebUIAccountState } from '../../api/proto';
import type { BookingEgress } from '../../api/server';

/** What the settings page needs from the server runtime. */
export interface ServerRuntimeSettings {
  bookingEgress?: BookingEgress;
  onOpenBrowserView?: () => void;
  /** Runs after the Soxy settings are saved, because they also set the booking egress. */
  onSoxySaved: () => void;
}

export interface SettingsPageProps {
  account: WebUIAccountState;
  onAuthenticate: () => void;
  hookForms: HookTargetForm[];
  hookLoadState: SettingsLoadState;
  hookSaving: boolean;
  onHookAdd: () => void;
  onHookReload: () => void;
  onHookChange: (index: number, value: HookTargetForm) => void;
  onHookRemove: (index: number) => void;
  onHookSave: () => void;
  serverRuntime: ServerRuntimeSettings;
  /** Only operators see and change the scanner's Soxy settings. */
  operator: boolean;
}

/** Loads the Soxy settings only when it is shown, so others never ask for them. */
function ScannerSettingsSection({ serverRuntime }: { serverRuntime: ServerRuntimeSettings }) {
	const scanner = useScannerSettings();
  const saveScanner = async () => {
    await scanner.save();
    serverRuntime.onSoxySaved();
  };
  return (
    <>
      <ScannerSettingsView controller={{ ...scanner, save: saveScanner }} bookingEgress={serverRuntime.bookingEgress} />
      <Divider />
    </>
  );
}

export function SettingsPage({
  account, onAuthenticate, hookForms, hookLoadState, hookSaving,
  onHookAdd, onHookReload, onHookChange, onHookRemove, onHookSave, serverRuntime, operator,
}: SettingsPageProps) {
  return (
    <Stack gap="xl">
      <PageHeader title="설정" description="CGV 로그인, 네트워크, 외부 알림을 관리합니다." />
      <AccountSettingsView account={account} onAuthenticate={onAuthenticate} onOpenBrowserView={serverRuntime.onOpenBrowserView} />
      <Divider />
      {operator ? <ScannerSettingsSection serverRuntime={serverRuntime} /> : null}
      <HookSettingsView forms={hookForms} loadState={hookLoadState} saving={hookSaving}
        onAdd={onHookAdd} onReload={onHookReload} onChange={onHookChange} onRemove={onHookRemove} onSave={onHookSave} />
    </Stack>
  );
}
