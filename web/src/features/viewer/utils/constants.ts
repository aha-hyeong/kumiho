// 뷰어 관련 상수

// 진행도 저장 간격 (밀리초) - 지나치게 잦은 API 호출을 막기 위해 최소 3초 간격으로 저장
export const PROGRESS_SAVE_INTERVAL = 3000;

// UI 자동 숨김 지연 시간 (밀리초)
export const UI_HIDE_DELAY = 2000;

// Wide 페이지 판단 기준 (가로 / 세로 비율)
// 일반 단행본 양면 스캔(B6/A5 등, 약 1.25~1.35)을 안정적으로 감지
export const WIDE_RATIO_THRESHOLD = 1.2;

// 세로 모드 최대 너비
export const VERTICAL_MAX_WIDTH = 760;
