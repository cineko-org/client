import { create } from '@bufbuild/protobuf';
import { MantineProvider } from '@mantine/core';
import { cleanup, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { StatusIndicator } from '../src/components/core/StatusIndicator';
import { accountIndicatorState } from '../src/shared/application';
import { WebUIAccountStateSchema } from '../src/api/proto';

beforeEach(() => {
  vi.stubGlobal('matchMedia', vi.fn<(query: string) => MediaQueryList>().mockImplementation((query) => ({
    matches: false, media: query, onchange: null,
    addEventListener: () => undefined, removeEventListener: () => undefined,
    addListener: () => undefined, removeListener: () => undefined, dispatchEvent: () => true,
  })));
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

describe('service status lights', () => {
  it.each([
    ['checking', '확인 중', 'orange'], ['off', '꺼짐', '#000000'],
    ['failed', '실패', 'red'], ['ready', '정상', 'green'],
  ] as const)('renders %s with its specified color and accessible status', (state, label, color) => {
    render(<MantineProvider><StatusIndicator label="CGV" state={state} /></MantineProvider>);
    const light = screen.getByRole('img', { name: `CGV: ${label}` });
    expect(light.closest('[style*="--indicator-color"]')?.getAttribute('style')).toContain(color);
  });

  it('distinguishes checking, signed out, failure and authenticated CGV states', () => {
    const cases = ['checking', 'unauthenticated', 'error', 'authenticated'] as const;
    expect(cases.map((value) => accountIndicatorState(create(WebUIAccountStateSchema, { state: { case: value, value: {} } })))).toEqual(['checking', 'off', 'failed', 'ready']);
  });
});
