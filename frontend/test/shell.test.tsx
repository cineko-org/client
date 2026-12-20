import { MantineProvider } from '@mantine/core';
import { cleanup, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AppShellView } from '../src/features/shell/ui/AppShellView';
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
		expect(screen.getAllByRole('button', { name: '홈' })).toHaveLength(2);
		expect(screen.getAllByRole('button', { name: '예매 찾기' })).toHaveLength(2);
		expect(screen.getAllByRole('button', { name: '좌석 프리셋' })).toHaveLength(2);
		expect(screen.getAllByRole('button', { name: '관제' })).toHaveLength(2);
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
		expect(screen.getAllByRole('button', { name: '오픈 통계' })).toHaveLength(2);
		expect(screen.queryByRole('status', { name: /^로그인:/ })).toBeNull();
	});
});
