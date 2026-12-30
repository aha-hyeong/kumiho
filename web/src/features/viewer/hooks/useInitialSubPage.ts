import { useLayoutEffect, useRef } from "react";
import { useViewerStore, type ReadingDirection, type ReadingMode } from "../../../stores/viewerStore";
import { getInitialSubPage } from "../../../utils/pageCalculator";
import type { PageMeta } from "../types";

interface UseInitialSubPageParams {
  chapterId: string | undefined;
  currentPage: number;
  readingMode: ReadingMode;
  readingDirection: ReadingDirection;
  pageMetaMap: Map<number, PageMeta>;
}

/**
 * 한 쪽 보기에서 펼침 페이지의 첫 반쪽을 정한다.
 * - 챕터, 보기 방식, 방향이 바뀌면 첫 반쪽부터 보여 준다.
 * - 페이지 이동이나 메타 갱신 때는 이미 정해진 반쪽을 덮어쓰지 않는다.
 */
export function useInitialSubPage({
  chapterId,
  currentPage,
  readingMode,
  readingDirection,
  pageMetaMap,
}: UseInitialSubPageParams) {
  const contextRef = useRef<string | null>(null);

  useLayoutEffect(() => {
    const context = `${chapterId}:${readingMode}:${readingDirection}`;
    const isContextChanged = contextRef.current !== context;
    contextRef.current = context;

    const { subPage, setSubPage } = useViewerStore.getState();
    const initialSubPage =
      readingMode === "single" ? getInitialSubPage(currentPage, pageMetaMap, readingDirection) : null;
    if (isContextChanged || initialSubPage === null || subPage === null) setSubPage(initialSubPage);
  }, [chapterId, currentPage, readingMode, readingDirection, pageMetaMap]);
}
