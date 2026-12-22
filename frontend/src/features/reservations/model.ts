import type { Monitor, Reservation } from '../../api/proto';
import { monitorStatus, reservationStatus } from '../../api/resources';

/**
 * Where a reservation stands for the person looking at the list. A seat hold
 * ("prepared") is split by what its monitor is doing, because the stored state
 * alone cannot tell an open payment window from a hold that has already ended.
 */
export type ReservationPhase =
  | 'awaitingPayment' | 'paymentUnknown' | 'unpaid'
  | 'booked' | 'cancelled' | 'cancellationCommitting' | 'cancellationUnknown';

export function reservationPhase(reservation: Reservation, monitors: Monitor[]): string {
  const status = reservationStatus(reservation);
  if (status !== 'prepared') return status;
  const holder = monitors.find((monitor) => monitor.id === reservation.monitorId && monitor.reservationId === reservation.id);
  const holderStatus = holder ? monitorStatus(holder) : '';
  if (holderStatus === 'triggered') return 'awaitingPayment';
  if (holderStatus === 'payment_unknown') return 'paymentUnknown';
  return 'unpaid';
}

export function reservationStatusLabel(phase: string): string {
  return ({
    awaitingPayment: '결제 대기',
    paymentUnknown: '결제 결과 확인 필요',
    unpaid: '결제 없이 종료',
    booked: '예약 완료',
    cancelled: '취소 완료',
    cancellationCommitting: '취소 처리 중',
    cancellationUnknown: '취소 결과 확인 필요',
  } as Record<string, string>)[phase] ?? phase;
}

export function reservationReference(phase: string, bookingNumber: string): string {
  if (bookingNumber) return bookingNumber;
  if (phase === 'awaitingPayment') return 'CGV가 좌석을 약 5분만 잡아 둡니다. 결제 화면에서 결제를 마치세요.';
  if (phase === 'paymentUnknown') return 'CGV 예매 내역에서 결제 여부를 확인하세요.';
  if (phase === 'booked') return '예매 번호와 취소는 CGV 예매 내역에서 확인하세요.';
  if (phase === 'unpaid') return '좌석 선점이 풀렸습니다.';
  if (phase === 'cancellationCommitting') return '취소 처리를 확인하는 중';
  if (phase === 'cancellationUnknown') return 'CGV 취소 내역 확인 필요';
  return '예매번호 없음';
}

export function reservationStatusColor(phase: string): string {
  if (phase === 'booked') return 'green';
  if (phase === 'awaitingPayment' || phase === 'paymentUnknown') return 'orange';
  return phase === 'cancelled' ? 'yellow' : 'gray';
}
