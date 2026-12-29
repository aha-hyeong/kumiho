// 뷰어 페이지 - 리팩토링된 버전
// 훅과 컴포넌트로 로직과 UI를 분리하여 유지보수성 향상

import { useEffect, useLayoutEffect, useCallback, useState, useRef, useMemo } from "react";
import { useLocation, useNavigate, useParams } from "react-router-dom";
import { useViewerStore } from "../stores/viewerStore";
import { seriesAPI } from "../api/client";
import { addFullscreenChangeListener, enterFullscreen, exitFullscreen, isFullscreen as isDocumentFullscreen } from "../utils/fullscreen";
import { useViewerAutoHide } from "../features/viewer/hooks/useViewerAutoHide";
import { ViewerSettings as ViewerSettingsModal } from "../components/viewer/ViewerSettings";

import { buildViewerRouteState } from "../utils/viewerRouteState";
import { rememberViewerReturnFocus } from "../utils/returnFocus";

// Feature imports
import {
  useBGM,
  useImagePreloader,
  useAdjacentChapters,
  useProgress,
  useViewerNavigation,
  useVerticalScroll,
  ViewerHeader,
  ViewerFooter,
  ChapterNavHint,
  PullIndicator,
  PageJumpModal,
  ViewerContent,
  useNextChapterPreloader,
  useProgressSync,
  SyncConfirmModal,
  useRestoreFullscreenAfterChapterSwitch,
  useExitFullscreenOnViewerUnmount,
  useVerticalRestoreLayout,
  VERTICAL_MAX_WIDTH,
  ChapterListModal,
} from "../features/viewer";
import { useViewerSync } from "../hooks/useViewerSync";
import { useReadingTime } from "../hooks/useReadingTime";
import { AlertModal } from "../components/modals/AlertModal";
import type { ViewerAnimationHandles } from "../features/viewer/types";
import { useTranslation } from "react-i18next";
import { usePreventBrowserZoom } from "../features/viewer/hooks/usePreventBrowserZoom";

import {
  getDisplayPages,
  getPrevTargetPage,
  getNextTargetPage,
  getInitialSubPage,
  getNextNavState,
  getPrevNavState,
} from "../utils/pageCalculator";
import { getViewportAnchorPosition } from "../features/viewer/utils/progressPosition";
import styles from "./Viewer.module.css";

import type { UseChapterLoaderReturn } from "../features/viewer/hooks/useChapterLoader";

export function ImageViewerRoute({ loaderData }: { loaderData: UseChapterLoaderReturn }) {
  const { chapterId } = useParams<{ chapterId: string }>();

  // 뷰어 스토어
  const {
    currentPage,
    totalPages,
    isUIVisible,
    isSettingsOpen,
    isFullscreen,
    settings,
    goToPage,
    toggleSettings,
    closeSettings,
    setFullscreen,
    setReadingMode,
    togglePageOffset,
    isIncognito,
    setCurrentPage,
    subPage,
    setSubPage,
  } = useViewerStore();
  const { t } = useTranslation();
  const navigate = useNavigate();
  const location = useLocation();
  const viewerFrom = typeof location.state?.from === "string" ? location.state.from : undefined;
  const routeIsIncognito = location.state?.isIncognito === true;
  const effectiveIncognito = isIncognito || routeIsIncognito;
  usePreventBrowserZoom(true);

  // ===== Custom Hooks =====

  // 챕터 로딩 데이터
  // Feature imports
  const {
    chapter,
    isLoading,
    error,
    seriesId,
    volumeId,
    pageMetaMap,
    isInitialScrollingRef,
    restorePosition = { currentPage: 1, anchorPage: 1, offsetRatio: 0 },
    viewStatus = "ready",
    setViewStatus = () => undefined,
  } = loaderData;
  const [viewerContentWidth, setViewerContentWidth] = useState(0);
  const [settledRestoreChapterId, setSettledRestoreChapterId] = useState<string | null>(null);
  const [syncAnchorPosition, setSyncAnchorPosition] = useState({
    anchorPage: restorePosition.anchorPage,
    offsetRatio: restorePosition.offsetRatio,
  });
  const viewerContentRef = useRef<HTMLDivElement>(null);
  const isRestoreSettled = settledRestoreChapterId === chapterId;

  const prevSubPageContextKeyRef = useRef<string | null>(null);

  // subPage 초기화/재계산: 챕터/모드/방향 변경 시 초기화하고,
  // pageMetaMap 갱신이나 이전/다음 페이지 이동으로 이미 설정된 subPage("left"/"right")는 덮어쓰지 않는다.
  useLayoutEffect(() => {
    const contextKey = `${chapterId ?? ""}:${settings.readingMode}:${settings.readingDirection}`;
    const isContextChanged = prevSubPageContextKeyRef.current !== contextKey;
    prevSubPageContextKeyRef.current = contextKey;

    if (settings.readingMode !== "single") {
      setSubPage(null);
      return;
    }

    const initialSubPage = getInitialSubPage(currentPage, pageMetaMap, settings.readingDirection);
    if (isContextChanged) {
      setSubPage(initialSubPage);
      return;
    }

    const currentSubPage = useViewerStore.getState().subPage;
    if (initialSubPage === null) {
      if (currentSubPage !== null) setSubPage(null);
    } else if (currentSubPage === null) {
      setSubPage(initialSubPage);
    }
  }, [chapterId, currentPage, settings.readingMode, settings.readingDirection, pageMetaMap, setSubPage]);

  // goToPage 래퍼: 페이지 점프 시 wide 이미지면 subPage도 설정
  const goToPageWithSubPage = useCallback(
    (page: number) => {
      goToPage(page);
      if (settings.readingMode === "single") {
        setSubPage(getInitialSubPage(page, pageMetaMap, settings.readingDirection));
      } else if (settings.readingMode === "vertical") {
        const pageEl = document.getElementById(`page-${page}`);
        if (pageEl) {
          pageEl.scrollIntoView({ block: "start" });
        }
      }
    },
    [goToPage, setSubPage, settings.readingMode, settings.readingDirection, pageMetaMap],
  );

  // 인접 챕터 탐색
  const {
    nextChapterId,
    prevChapterId,
    nextChapterTitle,
    prevChapterTitle,
    isLastChapterOfVolume,
    isAdjacentResolved,
  } = useAdjacentChapters({ volumeId, chapterId, seriesId });

  // 렌더링과 프리로딩이 같은 spread 계산을 사용한다.
  const displayPages = useMemo(() => getDisplayPages({
    currentPage,
    totalPages,
    readingMode: settings.readingMode,
    pageOffset: settings.pageOffset,
    pageMetaMap,
  }), [currentPage, totalPages, settings.readingMode, settings.pageOffset, pageMetaMap]);

  // 이미지 프리로딩
  const { imageLoading, handleImageLoad, maxAllowedPage } = useImagePreloader({
    chapter,
    chapterId,
    currentPage,
    totalPages,
    preloadCount: settings.preloadCount,
    readingMode: settings.readingMode,
    displayPages,
  });

  // [Fix] 단일/두쪽 보기 모드에서 초기 진입 시 이미지가 실제 로드되었을 때만 로딩 스피너를 제거한다.
  // SmartImageViewer의 onVisualReady가 이미지 디코딩 + opacity 전환 준비 완료 후 호출되므로 별도 타이머 불필요.
  useEffect(() => {
    if (settings.readingMode === "vertical" || viewStatus !== "rendering") return;

    const areAllCurrentPagesLoaded = displayPages.every((pageNum) => imageLoading[pageNum] === false);

    if (areAllCurrentPagesLoaded) {
      setViewStatus("ready");
    }
  }, [settings.readingMode, viewStatus, imageLoading, displayPages, setViewStatus]);

  // BGM 제어
  const isBgmReady = !isLoading && imageLoading[currentPage] === false;
  const { bgmInfo, isBgmPlaying, setIsBgmPlaying, audioRef } = useBGM({
    volumeId,
    chapterId,
    isReady: isBgmReady,
  });

  useLayoutEffect(() => {
    const content = viewerContentRef.current;
    if (!content) return;

    const updateWidth = () => {
      setViewerContentWidth(content.clientWidth);
    };

    updateWidth();

    if (!("ResizeObserver" in window)) {
      globalThis.addEventListener("resize", updateWidth);
      return () => globalThis.removeEventListener("resize", updateWidth);
    }

    const observer = new ResizeObserver(updateWidth);
    observer.observe(content);
    return () => observer.disconnect();
  }, [settings.readingMode]);

  useLayoutEffect(() => {
    const pos = getViewportAnchorPosition(viewerContentRef.current, totalPages, currentPage);
    setSyncAnchorPosition((prev) => {
      if (prev.anchorPage === pos.anchorPage && prev.offsetRatio === pos.offsetRatio) return prev;
      return pos;
    });
  }, [currentPage, totalPages, settings.readingMode, viewStatus]);

  // 진행도 저장
  const { saveProgress, handleVolumeCompletion } = useProgress({
    seriesId,
    chapterId,
    chapter,
    currentPage,
    readingMode: settings.readingMode,
    totalPages,
    isLoading,
    isIncognito: effectiveIncognito,
    isLastChapterOfVolume,
    isInitialScrollingRef,
    viewStatus,
    viewerContentRef,
  });

  // 진행도 동기화
  const { showSyncModal, serverProgress, handleConfirmSync, handleCloseModal } = useProgressSync({
    seriesId,
    chapter,
    currentPage: settings.readingMode === "vertical" ? restorePosition.currentPage : currentPage,
    isLoading,
    anchorPage: settings.readingMode === "vertical" ? restorePosition.currentPage : syncAnchorPosition.anchorPage,
    offsetRatio: settings.readingMode === "vertical" ? 0 : syncAnchorPosition.offsetRatio,
    viewStatus,
    isRestoreSettled,
  });

  useEffect(() => {
    if (isLoading || viewStatus !== "ready" || isRestoreSettled) return;

    if (settings.readingMode === "vertical") {
      let frameId = 0;
      let cancelled = false;
      const waitForInitialScrollToSettle = () => {
        if (cancelled) return;
        if (!isInitialScrollingRef.current) {
          setSettledRestoreChapterId(chapterId ?? null);
          return;
        }

        frameId = window.requestAnimationFrame(waitForInitialScrollToSettle);
      };

      frameId = window.requestAnimationFrame(waitForInitialScrollToSettle);

      return () => {
        cancelled = true;
        window.cancelAnimationFrame(frameId);
      };
    }

    if (currentPage !== restorePosition.currentPage) return;

    let frameId = 0;
    frameId = window.requestAnimationFrame(() => {
      setSettledRestoreChapterId(chapterId ?? null);
    });

    return () => {
      window.cancelAnimationFrame(frameId);
    };
  }, [
    chapterId,
    currentPage,
    isInitialScrollingRef,
    isLoading,
    isRestoreSettled,
    restorePosition.currentPage,
    settings.readingMode,
    viewStatus,
  ]);

  const { estimatedHeights } = useVerticalRestoreLayout({
    pageMetaMap,
    containerWidth:
      settings.readingMode === "vertical" ? Math.min(viewerContentWidth, VERTICAL_MAX_WIDTH) : viewerContentWidth,
    totalPages,
    fitMode: settings.fitMode,
  });

  const [showSeriesEndModal, setShowSeriesEndModal] = useState(false);
  const handleReachedSeriesEnd = useCallback(() => {
    if (isAdjacentResolved) {
      setShowSeriesEndModal(true);
    }
  }, [isAdjacentResolved]);
  // 세로 모드: 다음 챕터가 없는 것이 확정된 경우에만 하단 당김으로 시리즈 끝 안내를 띄운다.
  const verticalSeriesEndHandler = isAdjacentResolved && !nextChapterId ? handleReachedSeriesEnd : undefined;

  // 세로 스크롤 (vertical 모드)
  const { pullOffset, isTouching, activateSeriesEnd } = useVerticalScroll({
    readingMode: settings.readingMode,
    isLoading,
    currentPage,
    totalPages,
    nextChapterId,
    prevChapterId,
    pullThreshold: settings.pullThreshold,
    pullSensitivity: settings.pullSensitivity,
    saveProgress,
    handleVolumeCompletion,
    chapterId,
    isInitialScrollingRef,
    restorePosition,
    viewStatus,
    setViewStatus,
    viewerContentRef,
    imageLoading,
    onReachedSeriesEnd: verticalSeriesEndHandler,
  });

  // 읽기 모드 변경 핸들러: store 업데이트 + 서버 설정 저장
  const handleReadingModeChange = useCallback(
    async (mode: "single" | "double" | "vertical") => {
      setReadingMode(mode);
      if (seriesId) {
        try {
          await seriesAPI.updateViewerSettings(seriesId, { reading_mode: mode });
        } catch (e) {
          console.error("설정 저장 실패:", e);
        }
      }
    },
    [seriesId, setReadingMode],
  );

  // 전체화면 토글 핸들러
  const handleToggleFullscreen = useCallback(() => {
    try {
      if (!isDocumentFullscreen()) {
        enterFullscreen().catch(() => {});
      } else {
        exitFullscreen().catch(() => {});
      }
    } catch (err) {
      console.error("Fullscreen toggle failed:", err);
    }
  }, []);

  // ===== Zoom & Click Logic =====
  // Handled inside ViewerContent

  // Animation Ref for Keyboard Navigation
  const animationRef = useRef<ViewerAnimationHandles>(null);
  const [showPageJump, setShowPageJump] = useState(false);
  const [isChapterListOpen, setIsChapterListOpen] = useState(false);

  // 네비게이션
  const { handleNext, handlePrev, handleBack, showNextHint, showPrevHint, canGoNextChapter, canGoPrevChapter } = useViewerNavigation({
    currentPage,
    totalPages,
    readingMode: settings.readingMode,
    readingDirection: settings.readingDirection,
    keyboardDirection: settings.keyboardDirection,
    pageOffset: settings.pageOffset,
    pageMetaMap,
    subPage,
    setSubPage,
    nextChapterId,
    prevChapterId,
    saveProgress,
    isSettingsOpen,
    closeSettings,
    handleToggleFullscreen,
    animationRef: animationRef as React.RefObject<ViewerAnimationHandles>,
    currentChapterId: chapterId,
    seriesId,
    volumeId,
    onReachedSeriesEnd: handleReachedSeriesEnd,
  });

  // 다음 챕터 프리로딩
  // 현재 챕터의 첫 3페이지가 로딩되었거나, 전체 페이지가 적을 경우 로딩 완료로 간주
  const isCurrentChapterLoaded =
    !isLoading &&
    chapter &&
    (imageLoading[1] === false || (chapter.page_count > 0 && imageLoading[chapter.page_count] === false));

  useNextChapterPreloader({
    nextChapterId,
    currentChapterId: chapterId,
    isCurrentChapterLoaded: !!isCurrentChapterLoaded,
    preloadCount: 5,
    seriesId,
  });

  // 웹소켓 실시간 동기화 및 중복 세션 제어
  const { terminatedInfo } = useViewerSync({
    seriesId: seriesId || "",
    chapterId: chapter?.id,
    currentPage,
    isLoading,
    isIncognito: effectiveIncognito,
  });

  // 세션 종료 핸들러
  const handleTerminatedConfirm = useCallback(() => {
    rememberViewerReturnFocus(viewerFrom, seriesId, volumeId);
    if (viewerFrom) {
      navigate(viewerFrom, { replace: true });
      return;
    }
    navigate("/");
  }, [navigate, viewerFrom, seriesId, volumeId]);

  // 읽기 시간 측정 (활성화)
  useReadingTime(seriesId || undefined, !isLoading && !error, chapterId);

  // ===== Zoom & Click Logic =====
  // Handled inside ViewerContent

  // 브라우저 전체화면 상태와 스토어 동기화
  useEffect(() => {
    const handleFullscreenChange = () => {
      const isActuallyFullscreen = isDocumentFullscreen();
      if (isFullscreen !== isActuallyFullscreen) {
        setFullscreen(isActuallyFullscreen);
      }
    };

    return addFullscreenChangeListener(handleFullscreenChange);
  }, [isFullscreen, setFullscreen]);
  useRestoreFullscreenAfterChapterSwitch(chapterId);
  useExitFullscreenOnViewerUnmount();

  const { handleInteractionStart, handleInteractionEnd } = useViewerAutoHide({
    isUIVisible, isSettingsOpen, currentPage,
  });

  // 이전 뷰의 '기준 페이지'를 구하고 그 페이지의 디스플레이 셋을 구함
  const prevTargetPage = getPrevTargetPage(currentPage, settings.readingMode, pageMetaMap);
  let prevDisplayPages =
    prevTargetPage !== -1
      ? getDisplayPages({
          currentPage: prevTargetPage,
          totalPages,
          readingMode: settings.readingMode,
          pageOffset: settings.pageOffset,
          pageMetaMap: pageMetaMap,
        })
      : [];

  const nextTargetPage = getNextTargetPage(currentPage, totalPages, settings.readingMode, pageMetaMap);
  let nextDisplayPages =
    nextTargetPage !== -1
      ? getDisplayPages({
          currentPage: nextTargetPage,
          totalPages,
          readingMode: settings.readingMode,
          pageOffset: settings.pageOffset,
          pageMetaMap,
        })
      : [];

  // single 모드 스프레드 분할: 애니메이션 미리보기용 subPage 및 displayPages 계산
  let nextPreviewSubPage: typeof subPage = subPage;
  let prevPreviewSubPage: typeof subPage = subPage;

  if (settings.readingMode === "single") {
    const nextNav = getNextNavState(currentPage, totalPages, subPage, pageMetaMap, settings.readingDirection);
    if (nextNav) {
      nextDisplayPages = [nextNav.page];
      nextPreviewSubPage = nextNav.subPage;
    } else {
      // 챕터 끝 — 미리보기 없음
      nextDisplayPages = [];
      nextPreviewSubPage = null;
    }

    const prevNav = getPrevNavState(currentPage, subPage, pageMetaMap, settings.readingDirection);
    if (prevNav) {
      prevDisplayPages = [prevNav.page];
      prevPreviewSubPage = prevNav.subPage;
    } else {
      prevDisplayPages = [];
      prevPreviewSubPage = null;
    }
  }

  return (
    <div
      className={styles.viewerContainer}
      style={{ background: settings.backgroundColor }}
    >
      {/* BGM Audio Element - Rendered as early as possible to capture interactions */}
      {bgmInfo?.exists && bgmInfo.url && (
        <audio
          ref={audioRef}
          src={bgmInfo.url}
          playsInline
        />
      )}

      {error || !chapter ? (
        <div className={styles.viewerContent}>
          <div style={{ color: "white", textAlign: "center" }}>
            <p>{error || "챕터를 찾을 수 없습니다."}</p>
            <button
              onClick={handleBack}
              style={{ marginTop: 16, color: "white" }}
            >
              돌아가기
            </button>
          </div>
        </div>
      ) : (
        <>
          {/* 상단 바 */}
          <ViewerHeader
            state={{
              title: chapter.title,
              currentPage,
              totalPages,
              isUIVisible,
              isIncognito: effectiveIncognito,
              isFullscreen,
              bgmInfo,
              isBgmPlaying,
            }}
            actions={{
              onBack: handleBack,
              onToggleFullscreen: handleToggleFullscreen,
              onToggleSettings: toggleSettings,
              onToggleBgm: () => setIsBgmPlaying(!isBgmPlaying),
            }}
            onInteractionStart={handleInteractionStart}
            onInteractionEnd={handleInteractionEnd}
          />

          {/* 세로 모드 당김 인디케이터 */}
          {settings.readingMode === "vertical" && (
            <>
              <PullIndicator
                type="prev"
                pullOffset={pullOffset}
                pullThreshold={settings.pullThreshold}
                chapterId={prevChapterId}
                chapterTitle={prevChapterTitle}
                saveProgress={saveProgress}
              />
              <PullIndicator
                type="next"
                pullOffset={pullOffset}
                pullThreshold={settings.pullThreshold}
                chapterId={nextChapterId}
                chapterTitle={
                  verticalSeriesEndHandler
                    ? t("viewer.series_end.title", { defaultValue: "책의 마지막입니다." })
                    : nextChapterTitle
                }
                saveProgress={saveProgress}
                onActivate={verticalSeriesEndHandler ? activateSeriesEnd : undefined}
                labelText={
                  verticalSeriesEndHandler
                    ? t("viewer.guide.scroll_end_label", { defaultValue: "▼ 끝" })
                    : undefined
                }
                hintText={
                  verticalSeriesEndHandler
                    ? t("viewer.guide.scroll_end_hint", { defaultValue: "계속 아래로 스크롤하면 완독 안내" })
                    : undefined
                }
                ariaActionLabel={
                  verticalSeriesEndHandler
                    ? t("viewer.guide.aria_series_end", { defaultValue: "책의 마지막 안내 보기" })
                    : undefined
                }
              />
            </>
          )}

          {/* 이미지 영역 */}
          <div
            ref={viewerContentRef}
            data-viewer-content
            className={`${styles.viewerContent} ${styles[`mode${settings.readingMode.charAt(0).toUpperCase() + settings.readingMode.slice(1)}`]} ${styles[`direction${settings.readingDirection.charAt(0).toUpperCase() + settings.readingDirection.slice(1)}`]} ${settings.readingMode === "vertical" && viewStatus !== "ready" ? styles.viewerContentHidden : ""}`}
            style={{
              background: settings.backgroundColor,
              transform: settings.readingMode === "vertical" ? `translateY(${pullOffset * 0.3}px)` : "none",
              transition: !isTouching && pullOffset === 0 ? "transform 0.4s cubic-bezier(0.2, 0, 0.2, 1)" : "none",
              willChange: "transform",
            }}
          >
            <ViewerContent
              ref={animationRef}
              currentPage={currentPage}
              readingMode={settings.readingMode}
              readingDirection={settings.readingDirection}
              swipeDirection={settings.swipeDirection}
              clickDirection={settings.clickDirection}
              wheelDirection={settings.wheelDirection}
              fitMode={settings.fitMode}
              displayPages={displayPages}
              prevDisplayPages={prevDisplayPages}
              nextDisplayPages={nextDisplayPages}
              chapterId={chapter.id}
              totalPages={totalPages}
              maxAllowedPage={maxAllowedPage}
              imageLoading={imageLoading}
              handleImageLoad={handleImageLoad}
              onNext={handleNext}
              onPrev={handlePrev}
              onPageChange={setCurrentPage}
              transitionType={settings.pageTransition}
              subPage={subPage}
              nextPreviewSubPage={nextPreviewSubPage}
              prevPreviewSubPage={prevPreviewSubPage}
              pageMetaMap={pageMetaMap}
              isInitialScrolling={viewStatus !== "ready"}
              estimatedPageHeights={estimatedHeights}
              viewStatus={viewStatus}
              canGoNextChapter={canGoNextChapter}
              canGoPrevChapter={canGoPrevChapter}
            />
          </div>

          {/* 하단 바 */}
          <ViewerFooter
            currentPage={currentPage}
            totalPages={totalPages}
            isUIVisible={isUIVisible}
            readingMode={settings.readingMode}
            pageOffset={settings.pageOffset}
            nextChapterId={nextChapterId}
            onPrev={() => {
              if (settings.readingMode !== "vertical" && animationRef.current) animationRef.current.animatePrev();
              else void handlePrev();
            }}
            onNext={() => {
              if (settings.readingMode !== "vertical" && animationRef.current) animationRef.current.animateNext();
              else void handleNext();
            }}
            onGoToPage={goToPageWithSubPage}
            onPageJumpClick={() => setShowPageJump(true)}
            onReadingModeChange={handleReadingModeChange}
            onTogglePageOffset={togglePageOffset}
            onToggleChapterList={() => setIsChapterListOpen(true)}
            onInteractionStart={handleInteractionStart}
            onInteractionEnd={handleInteractionEnd}
          />

          {/* 시리즈 목록 드로어 */}
          <ChapterListModal
            seriesId={seriesId || ""}
            currentChapterId={chapterId}
            isOpen={isChapterListOpen}
            onClose={() => setIsChapterListOpen(false)}
            onNavigate={(id) => {
              const viewerState = buildViewerRouteState({ from: viewerFrom, isIncognito: effectiveIncognito });
              navigate(`/viewer/${id}`, { state: viewerState, replace: true });
            }}
          />

          {/* 설정 모달 */}
          {isSettingsOpen && <ViewerSettingsModal onClose={closeSettings} />}

          {/* 페이지 점프 모달 */}
          <PageJumpModal
            show={showPageJump}
            totalPages={totalPages}
            onClose={() => setShowPageJump(false)}
            onJump={goToPageWithSubPage}
          />

          {/* 챕터 이동 힌트 */}
          <ChapterNavHint
            type="next"
            title={nextChapterTitle || ""}
            show={showNextHint && !!nextChapterTitle}
          />
          <ChapterNavHint
            type="prev"
            title={prevChapterTitle || ""}
            show={showPrevHint && !!prevChapterTitle}
          />

          {/* 진행도 동기화 모달 */}
          <SyncConfirmModal
            show={showSyncModal}
            serverProgress={serverProgress}
            onConfirm={handleConfirmSync}
            onClose={handleCloseModal}
          />

          {/* 세션 강제 종료 알림 모달 */}
          <AlertModal
            isOpen={terminatedInfo.isOpen}
            type="warning"
            title={t("viewer.session.force_logout_title")}
            message={terminatedInfo.reason}
            onConfirm={handleTerminatedConfirm}
          />

          <AlertModal
            isOpen={showSeriesEndModal}
            type="info"
            title={t("viewer.series_end.title", { defaultValue: "책의 마지막입니다." })}
            message={t("viewer.series_end.message", { defaultValue: "확인을 누르면 이전 화면으로 이동합니다." })}
            confirmText={t("common.confirm")}
            cancelText={t("common.cancel")}
            showCancel={true}
            onConfirm={handleBack}
            onCancel={() => setShowSeriesEndModal(false)}
          />
        </>
      )}
    </div>
  );
}
