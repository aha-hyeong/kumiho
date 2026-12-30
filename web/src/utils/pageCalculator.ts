import type { ReadingMode, ReadingDirection, SubPage } from "../stores/viewerStore";
import type { PageMeta } from "../features/viewer/types";

interface PageCalculationParams {
  currentPage: number;
  totalPages: number;
  readingMode: ReadingMode;
  pageOffset: number;
  pageMetaMap: Map<number, PageMeta>;
}

// 현재 화면에 표시할 페이지 번호 배열 계산
export const getDisplayPages = ({
  currentPage,
  totalPages,
  readingMode,
  pageOffset,
  pageMetaMap,
}: PageCalculationParams): number[] => {
  if (readingMode === "vertical") {
    // 세로 모드는 한 번에 모든 페이지 렌더링 (또는 가상화)
    // 뷰어 컴포넌트에서 처리하므로 여기서는 빈 배열 혹은 전체 배열 리턴
    // (VerticalPage 로직은 별도이므로 여기서는 Single/Double 위주로 처리)
    return Array.from({ length: totalPages }, (_, i) => i + 1);
  }

  if (readingMode === "single") {
    return [currentPage];
  }

  // Double 모드 로직
  // 오프셋 1일 때 1페이지는 단독 표시 (표지)
  if (pageOffset === 1 && currentPage === 1) {
    return [1];
  }

  // Wide 페이지 감지 (현재 페이지가 Wide면 단독 표시)
  const currentMeta = pageMetaMap.get(currentPage);
  if (currentMeta?.isWide) {
    return [currentPage];
  }

  let startPage = currentPage;

  // 오프셋 보정: 짝수/홀수 시작점 맞춤
  if (pageOffset === 0) {
    if (startPage % 2 === 0) startPage--;
  } else {
    if (startPage % 2 !== 0) startPage--;
  }

  if (startPage < 1) startPage = 1;

  // 시작 페이지가 Wide면 단독 표시
  const startMeta = pageMetaMap.get(startPage);
  if (startMeta?.isWide && startPage !== currentPage) {
    return [currentPage];
  }

  // 다음 페이지가 Wide인지 확인
  const nextMeta = pageMetaMap.get(startPage + 1);
  if (nextMeta?.isWide) {
    // 다음 장이 Wide인데 현재 페이지가 짝수(왼쪽)라면, 오른쪽을 비워두거나 Wide를 위해 넘겨야 함?
    // 기존 로직: Wide 페이지는 무조건 단독 뷰.
    // 만약 startPage가 현재 페이지라면 그대로 단독 렌더링.
    if (startPage + 1 === currentPage) {
      return [currentPage];
    }
    // startPage만 보여줌
    return [startPage];
  }

  const pages = [startPage];
  if (startPage + 1 <= totalPages) {
    pages.push(startPage + 1);
  }

  return pages;
};

// 이전 화면의 기준 페이지. 두 쪽 보기에서는 지금 화면의 첫 쪽 바로 앞 쪽이 놓인 화면의 첫 쪽이다.
// 이동할 수 없으면 -1을 반환한다.
export const getPrevTargetPage = (params: PageCalculationParams): number => {
  const { currentPage, readingMode } = params;
  if (currentPage <= 1) return -1;
  if (readingMode !== "double") return currentPage - 1;

  const lastPageOfPrev = getDisplayPages(params)[0] - 1;
  if (lastPageOfPrev < 1) return 1;
  return getDisplayPages({ ...params, currentPage: lastPageOfPrev })[0];
};

// 다음 화면의 기준 페이지. 두 쪽 보기에서는 지금 화면에 실제로 보이는 마지막 쪽의 다음 쪽이다.
// 고정된 간격(2쪽)으로 이동하면 펼침 페이지 때문에 혼자 표시된 쪽 다음 쪽을 건너뛴다.
// 이동할 수 없으면 -1을 반환한다.
export const getNextTargetPage = (params: PageCalculationParams): number => {
  const { currentPage, totalPages, readingMode } = params;
  if (currentPage >= totalPages) return -1;
  if (readingMode !== "double") return currentPage + 1;

  const displayPages = getDisplayPages(params);
  const nextPage = Math.min(displayPages[displayPages.length - 1] + 1, totalPages);
  // 끝 쪽이 보이는 화면은 끝 쪽을 기준으로 삼아야 진행도와 완독이 저장된다.
  return getDisplayPages({ ...params, currentPage: nextPage }).includes(totalPages) ? totalPages : nextPage;
};

// ===== 스프레드 분할 네비게이션 =====

interface NavState {
  page: number;
  subPage: SubPage;
}

// 읽기 방향에 따른 첫 번째 / 마지막 subPage
const getFirstSubPage = (direction: ReadingDirection): "left" | "right" =>
  direction === "rtl" ? "right" : "left";

const getLastSubPage = (direction: ReadingDirection): "left" | "right" =>
  direction === "rtl" ? "left" : "right";

// wide 페이지에 처음 도달할 때의 subPage 결정
export const getInitialSubPage = (
  page: number,
  pageMetaMap: Map<number, PageMeta>,
  readingDirection: ReadingDirection,
): SubPage => {
  const meta = pageMetaMap.get(page);
  if (!meta?.isWide) return null;
  return getFirstSubPage(readingDirection);
};

// 다음 이동 시 { page, subPage } 계산 (single 모드 전용)
export const getNextNavState = (
  currentPage: number,
  totalPages: number,
  subPage: SubPage,
  pageMetaMap: Map<number, PageMeta>,
  readingDirection: ReadingDirection,
): NavState | null => {
  const currentMeta = pageMetaMap.get(currentPage);

  // 현재 wide 이미지 + subPage가 첫 번째 반쪽이면 → 반대쪽으로
  if (currentMeta?.isWide && subPage === getFirstSubPage(readingDirection)) {
    return { page: currentPage, subPage: getLastSubPage(readingDirection) };
  }

  // 마지막 페이지의 마지막 subPage면 → 이동 불가 (챕터 끝)
  if (currentPage >= totalPages) return null;

  // 다음 페이지로 이동
  const nextPage = currentPage + 1;
  const nextMeta = pageMetaMap.get(nextPage);
  return {
    page: nextPage,
    subPage: nextMeta?.isWide ? getFirstSubPage(readingDirection) : null,
  };
};

// 이전 이동 시 { page, subPage } 계산 (single 모드 전용)
export const getPrevNavState = (
  currentPage: number,
  subPage: SubPage,
  pageMetaMap: Map<number, PageMeta>,
  readingDirection: ReadingDirection,
): NavState | null => {
  const currentMeta = pageMetaMap.get(currentPage);

  // 현재 wide 이미지 + subPage가 마지막 반쪽이면 → 첫 번째로
  if (currentMeta?.isWide && subPage === getLastSubPage(readingDirection)) {
    return { page: currentPage, subPage: getFirstSubPage(readingDirection) };
  }

  // 첫 페이지의 첫 subPage면 → 이동 불가 (챕터 시작)
  if (currentPage <= 1) return null;

  // 이전 페이지로 이동
  const prevPage = currentPage - 1;
  const prevMeta = pageMetaMap.get(prevPage);
  return {
    page: prevPage,
    subPage: prevMeta?.isWide ? getLastSubPage(readingDirection) : null,
  };
};
