import { useCallback, useState } from 'react';
import { create } from '@bufbuild/protobuf';
import { api, createRequestID, errorMessage } from '../../api/client';
import {
	MutationIdentitySchema, ReservationResourceSchema, ResourceKindSchema, WebUIActionStatusSchema,
	WebUICancellationResultSchema, WebUIReservationCancellationRequestSchema, WebUIResourceDeletionSchema, type WebUIState,
} from '../../api/proto';
import { resourceRevision, stateMonitors, stateReservations } from '../../api/resources';
import type { Notify } from '../../components/core/feedback';
import { useExclusiveOperation } from '../../shared/useExclusiveOperation';
import { refreshAfterMutation } from '../../shared/refreshAfterMutation';

export function useReservations(state: WebUIState, userId: string, reload: () => Promise<WebUIState>, notify: Notify) {
  const [cancelId, setCancelId] = useState<string | null>(null);
  const { active, start, isRunning } = useExclusiveOperation();

  const cancel = useCallback(async (reservationId: string, commit: boolean) => {
    const release = start(reservationId);
    if (!release) return;
    setCancelId(null);
    try {
		const reservation = stateReservations(state).find((item) => item.id === reservationId);
		if (!reservation) return;
		const draft = await api('/api/reservations/cancel', WebUICancellationResultSchema, { method: 'POST' },
			WebUIReservationCancellationRequestSchema,
				create(WebUIReservationCancellationRequestSchema, {
					reservation, commit, headful: true,
				}));
		notify(commit ? '예매를 취소했습니다.' : `취소 검토 완료 · ${draft.refundAmount || '환불액 화면 확인'}`, {
        tone: commit ? 'warning' : 'info', important: commit,
      });
      await refreshAfterMutation(reload, notify);
    } catch (error) {
      notify(errorMessage(error), { tone: 'error', important: commit });
    } finally {
      release();
    }
	}, [notify, reload, start, state]);

  // Removes the record of a seat hold that ended without a payment.
  const remove = useCallback(async (reservationId: string) => {
    const release = start(reservationId);
    if (!release) return;
    try {
      const resource = state.resources.find((item) => item.resource.case === 'reservation' && item.resource.value.id === reservationId);
      const requestID = createRequestID();
      await api('/api/reservations', WebUIActionStatusSchema, {
        method: 'DELETE', headers: { 'X-Request-Id': requestID },
      }, WebUIResourceDeletionSchema,
        create(WebUIResourceDeletionSchema, {
          mutation: create(MutationIdentitySchema, {
            commandId: requestID, expectedRevision: BigInt(resourceRevision(resource)),
          }),
          userId, id: reservationId,
          kind: create(ResourceKindSchema, { kind: { case: 'reservation', value: create(ReservationResourceSchema) } }),
        }));
      notify('예약 기록을 삭제했습니다.');
      await refreshAfterMutation(reload, notify);
    } catch (error) {
      notify(errorMessage(error), { tone: 'error' });
      await reload();
    } finally {
      release();
    }
  }, [notify, reload, start, state, userId]);

  return {
			reservations: stateReservations(state), monitors: stateMonitors(state), remove, cancelId, setCancelId: (id: string | null) => { if (!isRunning()) setCancelId(id); }, cancelling: active !== null,
    reviewCancellation: (id: string) => cancel(id, false),
    confirmCancellation: () => cancelId ? cancel(cancelId, true) : undefined,
  };
}
