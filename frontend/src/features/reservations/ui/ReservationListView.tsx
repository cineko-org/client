import { Group, Modal, Stack, Text } from '@mantine/core';
import { DangerButton, PrimaryButton, SecondaryButton } from '../../../components/core/Actions';
import { EmptyState, Section } from '../../../components/core/Section';
import { StatusIndicator } from '../../../components/core/StatusIndicator';
import type { Monitor, Reservation } from '../../../api/proto';
import { reservationPhase, reservationReference, reservationStatusColor, reservationStatusLabel } from '../model';

export interface ReservationListViewProps {
  reservations: Reservation[];
  /** Monitors decide whether a seat hold still has its payment window open. */
  monitors: Monitor[];
  cancelId: string | null;
  cancelling: boolean;
  onReviewCancellation: (id: string) => void;
  onCancelRequest: (id: string | null) => void;
  onConfirmCancellation: () => void;
  /** Opens the payment window on this device. Absent where there is none to open. */
  onOpenPayment?: () => void;
  onRemove: (id: string) => void;
}

export function ReservationListView(props: ReservationListViewProps) {
  const { reservations, monitors, cancelId, cancelling, onReviewCancellation, onCancelRequest, onConfirmCancellation, onOpenPayment, onRemove } = props;
  return (
    <Section title="예약·취소" actions={<Text size="xs" c="dimmed">{reservations.length}건</Text>} subtle>
      {reservations.length === 0 ? <EmptyState>예약 기록이 없습니다.</EmptyState> : (
        <Stack gap="xs">
          {reservations.map((reservation) => {
            const phase = reservationPhase(reservation, monitors);
            return (
              <Stack key={reservation.id} gap="xs" bg="dark.6" p="md">
                <Group justify="space-between"><Text fw={600}>{reservation.bookingNumber || '예약'}</Text><StatusIndicator label={reservationStatusLabel(phase)} color={reservationStatusColor(phase)} /></Group>
                <Stack gap={2}><Text size="sm" c="dimmed">{reservation.seatLabels.join(' · ') || '좌석 준비 중'}</Text><Text size="sm" c="dimmed">{reservationReference(phase, reservation.bookingNumber)}</Text></Stack>
                {phase === 'booked' && reservation.bookingNumber ? <Group gap="xs"><SecondaryButton size="xs" disabled={cancelling} onClick={() => onReviewCancellation(reservation.id)}>취소 검토</SecondaryButton><DangerButton size="xs" disabled={cancelling} onClick={() => onCancelRequest(reservation.id)}>실제 취소</DangerButton></Group> : null}
                {phase === 'awaitingPayment' && onOpenPayment ? <Group gap="xs"><PrimaryButton size="xs" onClick={onOpenPayment}>결제 화면 열기</PrimaryButton></Group> : null}
                {phase === 'unpaid' ? <Group gap="xs"><SecondaryButton size="xs" disabled={cancelling} onClick={() => onRemove(reservation.id)}>기록 삭제</SecondaryButton></Group> : null}
              </Stack>
            );
          })}
        </Stack>
      )}
      <Modal opened={Boolean(cancelId)} onClose={() => onCancelRequest(null)} title="CGV 예매 취소">
        <Stack gap="lg"><Text size="sm">CGV 예매를 실제로 취소합니다. 계속할까요?</Text><Group justify="flex-end"><SecondaryButton onClick={() => onCancelRequest(null)}>돌아가기</SecondaryButton><PrimaryButton color="red" loading={cancelling} onClick={onConfirmCancellation}>실제 취소</PrimaryButton></Group></Stack>
      </Modal>
    </Section>
  );
}
