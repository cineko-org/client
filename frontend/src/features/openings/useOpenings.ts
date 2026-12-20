import { useCallback, useEffect, useRef, useState } from 'react';
import { createRequestID, logClientEvent } from '../../api/client';
import { emptyOpeningReport, isOpeningReport, type OpeningReport } from './model';

interface OpeningsState { phase: 'loading' | 'ready' | 'error'; report: OpeningReport }

export interface SurveySaveResult { ok: boolean; message: string }

/** The scanner records an opening within seconds; a minute keeps the page current without load. */
const refreshInterval = 60_000;

export function useOpenings() {
  const [state, setState] = useState<OpeningsState>({ phase: 'loading', report: emptyOpeningReport });
  const owner = useRef<AbortController | null>(null);
  const failureLogged = useRef(false);

  const load = useCallback(async () => {
    owner.current?.abort();
    const controller = new AbortController();
    owner.current = controller;
    const deadline = window.setTimeout(() => controller.abort(), 10_000);
    try {
      const response = await fetch('/api/openings', { signal: controller.signal, headers: { 'X-Request-Id': createRequestID() } });
      if (!response.ok) throw new Error(`opening report request failed: ${response.status}`);
      const report: unknown = await response.json();
      if (!isOpeningReport(report)) throw new Error('opening report response contract changed');
      if (owner.current !== controller) return;
      setState({ phase: 'ready', report });
      failureLogged.current = false;
    } catch (caught) {
      if (owner.current !== controller) return;
      setState((current) => ({ ...current, phase: 'error' }));
      if (!failureLogged.current) {
        logClientEvent('error', 'openings.load.failed', { scenario: 'schedule_collection', operation: 'load_opening_report', error: String(caught) });
        failureLogged.current = true;
      }
    } finally {
      window.clearTimeout(deadline);
      if (owner.current === controller) owner.current = null;
    }
  }, []);

  /** Replaces the surveyed theaters; the answer is the report with the new list. */
  const saveSurvey = useCallback(async (theaterIds: string[]): Promise<SurveySaveResult> => {
    try {
      const response = await fetch('/api/openings/survey', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json', 'X-Request-Id': createRequestID() },
        body: JSON.stringify({ theaterIds }),
      });
      const body: unknown = await response.json();
      if (!response.ok) {
        const message = (body as { error?: { message?: unknown } } | null)?.error?.message;
        return { ok: false, message: typeof message === 'string' && message ? message : '수집 극장을 저장하지 못했습니다.' };
      }
      if (!isOpeningReport(body)) throw new Error('opening report response contract changed');
      owner.current?.abort();
      owner.current = null;
      setState({ phase: 'ready', report: body });
      return { ok: true, message: '' };
    } catch (caught) {
      logClientEvent('error', 'openings.survey.save.failed', { scenario: 'schedule_collection', operation: 'update_survey_theaters', error: String(caught) });
      return { ok: false, message: '수집 극장을 저장하지 못했습니다.' };
    }
  }, []);

  useEffect(() => {
    let disposed = false;
    let timer: ReturnType<typeof setTimeout>;
    const poll = async () => { await load(); if (!disposed) timer = setTimeout(() => void poll(), refreshInterval); };
    timer = setTimeout(() => void poll(), 0);
    return () => { disposed = true; clearTimeout(timer); owner.current?.abort(); owner.current = null; };
  }, [load]);

  return {
    report: state.report, loading: state.phase === 'loading',
    error: state.phase === 'error' ? '오픈 통계를 불러오지 못했습니다.' : '', reload: load, saveSurvey,
  };
}
