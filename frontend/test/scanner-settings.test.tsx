import { act, cleanup, renderHook, waitFor } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import { useScannerSettings } from '../src/features/settings/useScannerSettings';
import { decodeScannerSettings } from '../src/features/settings/scannerModel';

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

/** Answers the scanner settings endpoint: GET with load(), PUT with save(body). */
function stubScannerEndpoint(load: () => Promise<Response>, save: (body: string) => Promise<Response>) {
  const fetchMock = vi.fn<typeof fetch>().mockImplementation(async (_input, init) => (
    init?.method === 'PUT' ? save(String(init.body)) : load()
  ));
  vi.stubGlobal('fetch', fetchMock);
  return fetchMock;
}

function failure(message: string) {
  return new Response(JSON.stringify({ error: { message } }), { status: 400 });
}

it.each(['null', 'false', '{}', '{"url":42,"hasToken":true}', '{"url":"","hasToken":"true"}'])('rejects malformed scanner settings: %s', payload => {
  expect(() => decodeScannerSettings(payload)).toThrow('SOXY 설정 응답');
});

it('keeps unavailable scanner settings distinct from a valid stored token', () => {
  expect(decodeScannerSettings('{"url":"","hasToken":false}')).toEqual({ url: '', hasToken: false });
});

it('loads Soxy without exposing the stored token and serializes save clicks', async () => {
  let finish: ((result: Response) => void) | undefined;
  const resultJSON = JSON.stringify({ url: 'http://soxy.local:8080', hasToken: true });
  const save = vi.fn<(body: string) => Promise<Response>>().mockImplementation(() => new Promise(resolve => { finish = resolve; }));
  stubScannerEndpoint(async () => new Response(resultJSON), save);
  const { result } = renderHook(() => useScannerSettings());
  await waitFor(() => expect(result.current.state.phase).toBe('ready'));
  expect(result.current.form).toEqual({ url: 'http://soxy.local:8080', token: '' });
  act(() => { void result.current.save(); void result.current.save(); });
  await waitFor(() => expect(save).toHaveBeenCalledTimes(1));
  expect(JSON.parse(save.mock.calls[0][0])).toEqual(result.current.form);
  await act(async () => finish?.(new Response(resultJSON)));
  await waitFor(() => expect(result.current.state.message).toContain('다음 조회부터 적용'));
  expect(save).toHaveBeenCalledTimes(1);
  expect(result.current.form.token).toBe('');
});

it('keeps an editable form after load or authentication failure', async () => {
  stubScannerEndpoint(async () => failure('invalid configuration'), async () => failure('Soxy returned HTTP 401'));
  const { result } = renderHook(() => useScannerSettings());
  await waitFor(() => expect(result.current.state.phase).toBe('error'));
  act(() => result.current.setForm({ url: 'http://soxy.local:8080', token: 'replacement' }));
  await act(async () => result.current.save());
  expect(result.current.state.phase).toBe('error');
  expect(result.current.state.message).toContain('401');
  expect(result.current.form.token).toBe('replacement');
});
