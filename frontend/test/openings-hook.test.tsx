import { act, cleanup, renderHook, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { useOpenings } from '../src/features/openings/useOpenings';

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });
const response = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } });
const report = (surveyTheaterIds: string[]) => ({ surveyTheaterIds, theaters: [] });

describe('opening statistics controller', () => {
  it('saves the survey list and takes the report the server answers with', async () => {
    const fetchMock = vi.fn<typeof fetch>().mockImplementation(async (_input, init) => {
      if (init?.method !== 'PUT') return response(report(['yongsan']));
      const { theaterIds } = JSON.parse(String(init.body)) as { theaterIds: string[] };
      if (theaterIds.includes('refused')) return response({ error: { message: '수집 극장은 4곳까지 고를 수 있습니다.' } }, 400);
      if (theaterIds.includes('silent')) return response({}, 500);
      if (theaterIds.includes('odd')) return response({ theaters: 'none' });
      return response(report(theaterIds));
    });
    vi.stubGlobal('fetch', fetchMock);
    const { result } = renderHook(() => useOpenings());
    await waitFor(() => expect(result.current.report.surveyTheaterIds).toEqual(['yongsan']));

    let outcome = { ok: false, message: '' };
    await act(async () => { outcome = await result.current.saveSurvey(['yongsan', 'centum']); });
    expect(outcome).toEqual({ ok: true, message: '' });
    expect(result.current.report.surveyTheaterIds).toEqual(['yongsan', 'centum']);
    const [path, init] = fetchMock.mock.calls.at(-1) ?? [];
    expect(path).toBe('/api/openings/survey');
    expect(new Headers(init?.headers).get('Content-Type')).toBe('application/json');

    await act(async () => { outcome = await result.current.saveSurvey(['refused']); });
    expect(outcome).toEqual({ ok: false, message: '수집 극장은 4곳까지 고를 수 있습니다.' });
    await act(async () => { outcome = await result.current.saveSurvey(['silent']); });
    expect(outcome).toEqual({ ok: false, message: '수집 극장을 저장하지 못했습니다.' });
    await act(async () => { outcome = await result.current.saveSurvey(['odd']); });
    expect(outcome).toEqual({ ok: false, message: '수집 극장을 저장하지 못했습니다.' });
    expect(result.current.report.surveyTheaterIds).toEqual(['yongsan', 'centum']);
  });
});
