import { MantineProvider } from '@mantine/core';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AppShellView, ShellAccount } from '../src/features/shell/ui/AppShellView';
import { cinekoTheme } from '../src/app/theme';
import { unauthenticatedAccount } from '../src/stories/fixtures';

beforeEach(() => {
	vi.stubGlobal('matchMedia', vi.fn<(query: string) => MediaQueryList>().mockImplementation((query) => ({
		matches: false, media: query, onchange: null,
		addEventListener: () => undefined, removeEventListener: () => undefined,
		addListener: () => undefined, removeListener: () => undefined,
		dispatchEvent: () => true,
	})));
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

describe('application shell', () => {
	it('keeps one navigation model across desktop and mobile surfaces', () => {
		const noop = vi.fn<() => void>();
		const { container } = render(
			<MantineProvider theme={cinekoTheme}>
				<AppShellView
					activeSection="home"
					loading={false}
					connection={{ status: 'ready', message: '', lastSuccessfulAt: '', retrying: false }}
					account={unauthenticatedAccount}
					soxyStatus="ready"
					userName="김운영"
					operator
					unreadNotices={0}
					feedback={null}
					onNavigate={noop}
					onOpenNotifications={noop}
					onOpenSettings={noop}
					onDismissFeedback={noop}
					onRetryConnection={noop}
				>
					<div>본문</div>
				</AppShellView>
			</MantineProvider>,
		);

		expect(screen.getByRole('navigation')).not.toBeNull();
		expect(screen.queryByText('신규 조회')).toBeNull();
		expect(screen.getByRole('img', { name: 'SOXY: 정상' })).not.toBeNull();
		expect(screen.queryByText('예매 프록시')).toBeNull();
		expect(screen.queryByRole('button', { name: /^(나가기|종료)$/ })).toBeNull();
		expect(screen.getByRole('button', { name: '알림' })).not.toBeNull();
		expect(screen.getByRole('button', { name: '설정' })).not.toBeNull();
		expect(container.querySelector('footer')?.classList.contains('mantine-hidden-from-sm')).toBe(true);
		// The sidebar and the phone footer; the stylesheet hides one of them by width.
		expect(screen.getAllByRole('button', { name: '홈', hidden: true })).toHaveLength(2);
		expect(screen.getAllByRole('button', { name: '예매 찾기', hidden: true })).toHaveLength(2);
		expect(screen.getAllByRole('button', { name: '좌석 프리셋', hidden: true })).toHaveLength(2);
		expect(screen.getAllByRole('button', { name: '관제', hidden: true })).toHaveLength(2);
		expect(screen.getByRole('status', { name: '로그인: 김운영' })).not.toBeNull();
	});

	it('hides the operations section from a person who is not an operator', () => {
		const noop = vi.fn<() => void>();
		render(
			<MantineProvider theme={cinekoTheme}>
				<AppShellView
					activeSection="home"
					loading={false}
					connection={{ status: 'ready', message: '', lastSuccessfulAt: '', retrying: false }}
					account={unauthenticatedAccount}
					soxyStatus="ready"
					userName=""
					operator={false}
					unreadNotices={0}
					feedback={null}
					onNavigate={noop}
					onOpenNotifications={noop}
					onOpenSettings={noop}
					onDismissFeedback={noop}
					onRetryConnection={noop}
				>
					<div>본문</div>
				</AppShellView>
			</MantineProvider>,
		);
		expect(screen.queryByRole('button', { name: '관제' })).toBeNull();
		expect(screen.getAllByRole('button', { name: '오픈 통계', hidden: true })).toHaveLength(2);
		expect(screen.queryByRole('status', { name: /^로그인:/ })).toBeNull();
	});

	it('signs the person out from the account menu, with a hint about rawsector', async () => {
		const signOut = vi.fn<() => void>();
		render(
			<MantineProvider theme={cinekoTheme}>
				<ShellAccount userName="김운영" operator={false} onSignOut={signOut} />
			</MantineProvider>,
		);
		fireEvent.click(screen.getByRole('button', { name: '계정: 김운영' }));
		const item = await screen.findByRole('menuitem', { name: '로그아웃' });
		expect(screen.getByText(/rawsector 계정에서도 로그아웃됩니다/)).not.toBeNull();
		fireEvent.click(item);
		await waitFor(() => expect(signOut).toHaveBeenCalledTimes(1));
	});

	it('offers no sign-out without the sign-in proxy', () => {
		render(
			<MantineProvider theme={cinekoTheme}>
				<ShellAccount userName="local-dev" operator />
			</MantineProvider>,
		);
		expect(screen.getByRole('status', { name: '로그인: local-dev' })).not.toBeNull();
		expect(screen.queryByRole('button', { name: /^계정:/ })).toBeNull();
		expect(screen.queryByText('로그아웃')).toBeNull();
	});
});
