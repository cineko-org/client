import { Divider, Stack } from '@mantine/core';
import { PageHeader } from '../../components/core/PageHeader';
import { AccountSettingsView } from '../../features/settings/ui/AccountSettingsView';
import { ProxySettingsView, type ProxySettingsViewProps } from '../../features/settings/ui/ProxySettingsView';
import { HookSettingsView } from '../../features/settings/ui/HookSettingsView';
import { ScannerSettingsView } from '../../features/settings/ui/ScannerSettingsView';
import { useScannerSettings } from '../../features/settings/useScannerSettings';
import type { HookTargetForm } from '../../features/settings/hookModel';
import type { WebUIAccountState } from '../../api/proto';
import type { BookingEgress } from '../../api/server';

/** What the settings page needs from the server build. Absent in the desktop build. */
export interface ServerRuntimeSettings {
  bookingEgress?: BookingEgress;
  onOpenBrowserView?: () => void;
  /** Runs after the Soxy settings are saved, because they also set the booking egress. */
  onSoxySaved: () => void;
}

export interface SettingsPageProps extends ProxySettingsViewProps {
  account: WebUIAccountState;
  onAuthenticate: () => void;
  hookAvailable: boolean;
  hookForms: HookTargetForm[];
  hookLoadState: ProxySettingsViewProps['loadState'];
  hookSaving: boolean;
  onHookAdd: () => void;
  onHookReload: () => void;
  onHookChange: (index: number, value: HookTargetForm) => void;
  onHookRemove: (index: number) => void;
  onHookSave: () => void;
  serverRuntime?: ServerRuntimeSettings;
}

export function SettingsPage({
  account, onAuthenticate, hookAvailable, hookForms, hookLoadState, hookSaving,
  onHookAdd, onHookReload, onHookChange, onHookRemove, onHookSave, serverRuntime, ...proxy
}: SettingsPageProps) {
	const scanner = useScannerSettings();
  const saveScanner = async () => {
    await scanner.save();
    serverRuntime?.onSoxySaved();
  };
  return (
    <Stack gap="xl">
      <PageHeader title="설정" description="CGV 로그인, 네트워크, 외부 알림을 관리합니다." />
      <AccountSettingsView account={account} onAuthenticate={onAuthenticate} onOpenBrowserView={serverRuntime?.onOpenBrowserView} />
      <Divider />
      <ScannerSettingsView controller={{ ...scanner, save: saveScanner }} bookingEgress={serverRuntime?.bookingEgress} />
      <Divider />
      {/* The server build routes the booking browser through Soxy, so it has no separate proxy to edit. */}
      {serverRuntime ? null : <><ProxySettingsView {...proxy} /><Divider /></>}
      <HookSettingsView available={hookAvailable} forms={hookForms} loadState={hookLoadState} saving={hookSaving}
        onAdd={onHookAdd} onReload={onHookReload} onChange={onHookChange} onRemove={onHookRemove} onSave={onHookSave} />
    </Stack>
  );
}
