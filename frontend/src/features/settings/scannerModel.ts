import type { BookingEgress } from '../../api/server';

export interface ScannerForm {
  url: string;
  token: string;
}

export interface ScannerState {
  phase: 'loading' | 'ready' | 'saving' | 'error';
  hasToken: boolean;
  message: string;
}

interface SavedScannerSettings {
  url: string;
  hasToken: boolean;
}

// Validate the desktop boundary instead of trusting a TypeScript assertion.
export function decodeScannerSettings(payload: string): SavedScannerSettings {
  const value: unknown = JSON.parse(payload);
  if (!value || typeof value !== 'object' ||
      !('url' in value) || typeof value.url !== 'string' ||
      !('hasToken' in value) || typeof value.hasToken !== 'boolean') {
    throw new Error('SOXY 설정 응답이 올바르지 않습니다.');
  }
  return { url: value.url, hasToken: value.hasToken };
}

export interface ScannerSettingsController {
  available: boolean;
  form: ScannerForm;
  state: ScannerState;
  setForm: (form: ScannerForm) => void;
  load: () => Promise<void>;
  save: () => Promise<void>;
}

/** Says which CGV traffic Soxy carries. Only the server build passes a booking policy. */
export function scannerUsageDescription(bookingEgress?: BookingEgress): string {
  switch (bookingEgress) {
    case 'soxy':
      return '일정·영화·포스터 수집과 로그인·좌석 선택·결제에 모두 사용합니다.';
    case 'blocked':
      return 'CGV 요청은 모두 SOXY를 거칩니다. SOXY를 저장하기 전에는 수집과 로그인·예매 브라우저가 열리지 않습니다.';
    case 'direct':
      return '일정·영화·포스터 수집에 사용합니다. 로그인·좌석 선택·결제는 직접 연결하도록 설정되어 있습니다.';
    default:
      return '일정·영화·포스터 수집에 사용합니다. 로그인·좌석 선택·결제에는 사용하지 않습니다.';
  }
}
