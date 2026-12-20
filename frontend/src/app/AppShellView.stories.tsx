import type { Meta, StoryObj } from '@storybook/react-vite';
import { AppShellView } from '../features/shell/ui/AppShellView';
import { HomePage } from './HomePage';
import { authenticatedAccount, checkingAccount, unauthenticatedAccount } from '../stories/fixtures';
import { create } from '@bufbuild/protobuf';
import { WebUIAccountStateSchema } from '../api/proto';

const noop = () => undefined;

const meta = {
  title: 'Client/Application',
  component: AppShellView,
  args: {
    activeSection: 'home',
    loading: false,
    connection: { status: 'ready', message: '', lastSuccessfulAt: '2026-08-12T08:00:00Z', retrying: false },
    account: authenticatedAccount,
    soxyStatus: 'off',
    userName: '김운영',
    operator: true,
    unreadNotices: 2,
    feedback: null,
    onNavigate: noop,
    onOpenNotifications: noop,
    onOpenSettings: noop,
    onDismissFeedback: noop,
    onRetryConnection: noop,
    children: <HomePage monitors={4} runningMonitors={2} presets={5} reservations={1} onMonitors={noop} onNewMonitor={noop} />,
  },
} satisfies Meta<typeof AppShellView>;

export default meta;
type Story = StoryObj<typeof meta>;
export const Home: Story = {};
/** A signed-in admin who is not an operator: no operations section. */
export const NonOperator: Story = { args: { userName: 'guest-admin@example.com', operator: false } };
/** The name is not known yet while the server has not answered. */
export const UnknownUser: Story = { args: { userName: '', operator: false } };
export const DirectAndSignedOut: Story = { args: { account: unauthenticatedAccount, soxyStatus: 'off', unreadNotices: 0 } };
export const CheckingServices: Story = { args: { account: checkingAccount, soxyStatus: 'checking' } };
export const ReadyServices: Story = { args: { account: authenticatedAccount, soxyStatus: 'ready' } };
export const FailedServices: Story = { args: { soxyStatus: 'failed', account: create(WebUIAccountStateSchema, { state: { case: 'error', value: {} } }) } };
export const Loading: Story = { args: { loading: true } };
export const Feedback: Story = { args: { feedback: { tone: 'success', message: '프록시 설정을 저장했습니다.' } } };
export const CentralUnavailable: Story = {
  args: { connection: { status: 'unavailable', message: 'connection refused', lastSuccessfulAt: '', retrying: false } },
};
export const CentralStale: Story = {
  args: { connection: { status: 'stale', message: 'timeout', lastSuccessfulAt: '2026-08-12T08:00:00Z', retrying: false } },
};
export const CentralRetrying: Story = {
  args: { connection: { status: 'unavailable', message: 'connection refused', lastSuccessfulAt: '', retrying: true } },
};
export const MobileHome: Story = {
  globals: { viewport: { value: 'phone', isRotated: false } },
};
export const MobileNonOperator: Story = {
  args: { userName: '이관리', operator: false },
  globals: { viewport: { value: 'phone', isRotated: false } },
};
