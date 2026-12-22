import { create } from '@bufbuild/protobuf';
import { MantineProvider } from '@mantine/core';
import { act, cleanup, fireEvent, render, renderHook, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  MonitorSchema, MonitorStateSchema, MonitorTriggeredSchema, ReservationBookedSchema, ReservationPreparedSchema,
  ReservationSchema, ResourceIdentitySchema, ResourceSchema, WebUIStateSchema,
} from '../src/api/proto';
import { ReservationListView } from '../src/features/reservations/ui/ReservationListView';
import { useReservations } from '../src/features/reservations/useReservations';

beforeEach(() => {
  vi.stubGlobal('matchMedia', vi.fn<(query: string) => MediaQueryList>().mockImplementation((query) => ({
    matches: false, media: query, onchange: null,
    addEventListener: () => undefined, removeEventListener: () => undefined,
    addListener: () => undefined, removeListener: () => undefined, dispatchEvent: () => true,
  })));
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

const prepared = { case: 'prepared' as const, value: create(ReservationPreparedSchema) };
const held = create(ReservationSchema, { id: 'held', monitorId: 'm', seatLabels: ['E10', 'E11'], state: prepared });
const ended = create(ReservationSchema, { id: 'ended', monitorId: 'gone', seatLabels: ['F1'], state: prepared });
const booked = create(ReservationSchema, { id: 'booked', bookingNumber: '1234-5678', state: { case: 'booked', value: create(ReservationBookedSchema) } });
// Paid in the payment window, where Cineko sees no booking number.
const unnumbered = create(ReservationSchema, { id: 'unnumbered', state: { case: 'booked', value: create(ReservationBookedSchema) } });
const holder = create(MonitorSchema, {
  id: 'm', reservationId: 'held',
  state: create(MonitorStateSchema, { state: { case: 'triggered', value: create(MonitorTriggeredSchema) } }),
});
const noop = () => undefined;

describe('reservation list', () => {
  it('offers the payment window for an open hold and removal for one that has ended', () => {
    const onOpenPayment = vi.fn<() => void>();
    const onRemove = vi.fn<(id: string) => void>();
    render(<MantineProvider><ReservationListView
      reservations={[held, ended, booked, unnumbered]} monitors={[holder]} cancelId={null} cancelling={false}
      onReviewCancellation={noop} onCancelRequest={noop} onConfirmCancellation={noop}
      onOpenPayment={onOpenPayment} onRemove={onRemove}
    /></MantineProvider>);

    expect(screen.getAllByRole('button', { name: '결제 화면 열기' })).toHaveLength(1);
    fireEvent.click(screen.getByRole('button', { name: '결제 화면 열기' }));
    expect(onOpenPayment).toHaveBeenCalledTimes(1);

    expect(screen.getAllByRole('button', { name: '기록 삭제' })).toHaveLength(1);
    fireEvent.click(screen.getByRole('button', { name: '기록 삭제' }));
    expect(onRemove).toHaveBeenCalledWith('ended');

    expect(screen.getAllByRole('button', { name: '취소 검토' })).toHaveLength(1);
    expect(screen.getByText('예매 번호와 취소는 CGV 예매 내역에서 확인하세요.')).toBeTruthy();
  });

  it('shows no payment button where there is no payment window to open', () => {
    render(<MantineProvider><ReservationListView
      reservations={[held]} monitors={[holder]} cancelId={null} cancelling={false}
      onReviewCancellation={noop} onCancelRequest={noop} onConfirmCancellation={noop} onRemove={noop}
    /></MantineProvider>);
    expect(screen.queryByRole('button', { name: '결제 화면 열기' })).toBeNull();
    expect(screen.getByText('결제 대기')).toBeTruthy();
  });
});

describe('removing a reservation record', () => {
  const state = create(WebUIStateSchema, { resources: [create(ResourceSchema, {
    identity: create(ResourceIdentitySchema, { id: 'ended', revision: 3n }),
    resource: { case: 'reservation', value: ended },
  })] });

  it('asks the server to delete the record at the revision it has', async () => {
    const fetchMock = vi.fn<typeof fetch>().mockResolvedValue(new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } }));
    vi.stubGlobal('fetch', fetchMock);
    const reload = vi.fn<() => Promise<typeof state>>().mockResolvedValue(state);
    const notify = vi.fn<(message: string, options?: object) => void>();
    const { result } = renderHook(() => useReservations(state, 'local-user', reload, notify));

    await act(async () => { await result.current.remove('ended'); });

    const [path, init] = fetchMock.mock.calls[0];
    expect(String(path)).toBe('/api/reservations');
    expect(init?.method).toBe('DELETE');
    expect(JSON.parse(String(init?.body))).toMatchObject({
      userId: 'local-user', id: 'ended', kind: { reservation: {} }, mutation: { expectedRevision: '3' },
    });
    expect(notify).toHaveBeenCalledWith('예약 기록을 삭제했습니다.');
    expect(reload).toHaveBeenCalled();
    expect(result.current.monitors).toEqual([]);
  });

  it('reports a refused removal and reloads the list', async () => {
    vi.stubGlobal('fetch', vi.fn<typeof fetch>().mockResolvedValue(
      new Response(JSON.stringify({ error: { message: '다른 변경사항이 먼저 저장되었습니다.' } }), { status: 409, headers: { 'Content-Type': 'application/json' } }),
    ));
    const reload = vi.fn<() => Promise<typeof state>>().mockResolvedValue(state);
    const notify = vi.fn<(message: string, options?: object) => void>();
    const { result } = renderHook(() => useReservations(state, 'local-user', reload, notify));

    await act(async () => { await result.current.remove('ended'); });

    expect(notify).toHaveBeenCalledWith(expect.any(String), { tone: 'error' });
    expect(reload).toHaveBeenCalledTimes(1);
  });
});
