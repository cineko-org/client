import { useCallback, useState } from 'react';
import { DatesProvider } from '@mantine/dates';
import { MantineProvider } from '@mantine/core';
import { useApplicationState } from '../features/application/useApplicationState';
import { useMonitors } from '../features/monitors/useMonitors';
import { MonitorRetryDialog } from '../features/monitors/ui/MonitorRetryDialog';
import { unreadNoticeCount } from '../features/notifications/model';
import { NotificationDrawerView } from '../features/notifications/ui/NotificationDrawerView';
import { useNotifications } from '../features/notifications/useNotifications';
import { usePresets } from '../features/presets/usePresets';
import { useReservations } from '../features/reservations/useReservations';
import { useServerRuntime } from '../features/application/useServerRuntime';
import { canSignOut, userDisplayName } from '../features/application/model';
import { signOut } from '../api/server';
import { useHookSettings } from '../features/settings/useHookSettings';
import { AppShellView } from '../features/shell/ui/AppShellView';
import { AppRoutes } from './AppRoutes';
import { cinekoTheme } from './theme';
import { useRouter } from './useRouter';

function applicationStyleNonce(): string {
	return document.querySelector<HTMLMetaElement>('meta[name="cineko-style-nonce"]')?.content ?? '';
}

function CinekoApplication() {
  const [notificationsOpened, setNotificationsOpened] = useState(false);
  const notifications = useNotifications();
	const application = useApplicationState(notifications.notify, notifications.load);
  const { operator } = application.user;
  const {
    route, activeSection, navigate, navigateSection, openSettings,
  } = useRouter(operator);
  const goToMonitors = useCallback(() => navigate({ name: 'monitors' }), [navigate]);
  const goToPresets = useCallback(() => navigate({ name: 'presets' }), [navigate]);
  const serverRuntime = useServerRuntime();
  const hooks = useHookSettings(route.name === 'settings', notifications.notify);
  const presets = usePresets(
    application.state, application.userId, application.reload,
    notifications.notify, goToPresets,
  );
  const { account } = application.runtime;
  const { readAnnouncesHeldSeats } = hooks;
  const readMonitorReadiness = useCallback(
    async () => ({ account, announced: await readAnnouncesHeldSeats() }), [account, readAnnouncesHeldSeats],
  );
  const monitors = useMonitors(
    application.state, application.userId, application.reload, notifications.notify, goToMonitors, readMonitorReadiness,
  );
  const reservations = useReservations(
    application.state, application.userId, application.reload, notifications.notify,
  );
  const showNotifications = () => {
    notifications.markRead();
    setNotificationsOpened(true);
  };

  return (
    <>
      <AppShellView
        activeSection={activeSection}
        loading={application.loading}
        connection={application.connection}
        account={application.runtime.account}
        soxyStatus={application.runtime.scanner ?? 'checking'}
        userName={userDisplayName(application.user)}
        operator={operator}
        onSignOut={canSignOut(application.user) ? () => signOut() : undefined}
        unreadNotices={unreadNoticeCount(notifications.notices)}
        feedback={notifications.feedback}
        onNavigate={navigateSection}
        onOpenNotifications={showNotifications}
        onOpenSettings={openSettings}
        onDismissFeedback={notifications.dismissFeedback}
        onRetryConnection={application.retryConnection}
        onOpenBrowserView={serverRuntime.openBrowserView}
      >
        <AppRoutes
          route={route}
          application={application}
          monitors={monitors}
          presets={presets}
          reservations={reservations}
          hooks={hooks}
          serverRuntime={serverRuntime}
          operator={operator}
          onNavigate={navigate}
          onMonitors={goToMonitors}
          onPresets={goToPresets}
        />
      </AppShellView>
      <NotificationDrawerView
        opened={notificationsOpened}
        notices={notifications.notices}
        onClose={() => setNotificationsOpened(false)}
        onClear={notifications.clear}
      />
      <MonitorRetryDialog
        monitor={monitors.retryMonitor}
        acknowledged={monitors.retryAcknowledged}
        submitting={Boolean(monitors.mutationId)}
        onAcknowledgedChange={monitors.setRetryAcknowledged}
        onClose={monitors.cancelRetry}
        onConfirm={() => void monitors.confirmRetry()}
      />
    </>
  );
}

export function App() {
  return (
    <MantineProvider forceColorScheme="dark" getStyleNonce={applicationStyleNonce} theme={cinekoTheme}>
      <DatesProvider settings={{ locale: 'ko', firstDayOfWeek: 0, weekendDays: [0, 6] }}>
        <CinekoApplication />
      </DatesProvider>
    </MantineProvider>
  );
}
