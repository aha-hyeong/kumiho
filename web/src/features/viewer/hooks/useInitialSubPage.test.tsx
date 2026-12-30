import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, renderHook } from "@testing-library/react";
import { useInitialSubPage } from "./useInitialSubPage";
import { useViewerNavigation } from "./useViewerNavigation";
import { useViewerStore, type ReadingDirection } from "../../../stores/viewerStore";
import type { PageMeta } from "../types";

vi.mock("react-router-dom", () => ({
  useNavigate: () => vi.fn(),
  useLocation: () => ({ state: {} }),
}));

const initialSettings = useViewerStore.getState().settings;
const metaOf = (widePages: number[]) =>
  new Map<number, PageMeta>(
    [1, 2, 3, 4, 5, 6].map((pageNumber) => {
      const isWide = widePages.includes(pageNumber);
      return [pageNumber, { pageNumber, width: isWide ? 2600 : 1100, height: 1600, isWide }];
    }),
  );

function mountViewer(direction: ReadingDirection, widePages: number[], currentPage = 1) {
  useViewerStore.setState({
    currentPage,
    totalPages: 6,
    subPage: null,
    settings: { ...initialSettings, readingMode: "single", readingDirection: direction },
  });
  return renderHook(
    ({ pageMetaMap, chapterId }) => {
      const store = useViewerStore();
      useInitialSubPage({
        chapterId,
        currentPage: store.currentPage,
        readingMode: store.settings.readingMode,
        readingDirection: store.settings.readingDirection,
        pageMetaMap,
      });
      const navigation = useViewerNavigation({
        currentPage: store.currentPage,
        totalPages: store.totalPages,
        readingMode: store.settings.readingMode,
        readingDirection: store.settings.readingDirection,
        keyboardDirection: "ltr",
        pageOffset: 0,
        pageMetaMap,
        subPage: store.subPage,
        setSubPage: store.setSubPage,
        nextChapterId: null,
        prevChapterId: null,
        saveProgress: async () => {},
        isSettingsOpen: false,
        closeSettings: vi.fn(),
        handleToggleFullscreen: vi.fn(),
        currentChapterId: chapterId,
      });
      return { ...navigation, position: `${store.currentPage}${store.subPage?.[0].toUpperCase() ?? ""}` };
    },
    { initialProps: { pageMetaMap: metaOf(widePages), chapterId: "chapter-1" } },
  );
}

const press = (key: string) => act(async () => { window.dispatchEvent(new KeyboardEvent("keydown", { key })); });

beforeEach(() => localStorage.clear());
afterEach(cleanup);

describe("half pages of a spread in single mode", () => {
  it.each([
    { direction: "ltr" as const, order: ["1L", "1R", "2", "3L", "3R", "4L", "4R", "5", "6L", "6R"] },
    { direction: "rtl" as const, order: ["1R", "1L", "2", "3R", "3L", "4R", "4L", "5", "6R", "6L"] },
  ])("shows both halves going forward and back ($direction)", async ({ direction, order }) => {
    const { result } = mountViewer(direction, [1, 3, 4, 6]);
    const forward = [result.current.position];
    while (forward.length < order.length) {
      await act(async () => { await result.current.handleNext(); });
      forward.push(result.current.position);
    }
    expect(forward).toEqual(order);

    const backward = [result.current.position];
    while (backward.length < order.length) {
      await act(async () => { await result.current.handlePrev(); });
      backward.push(result.current.position);
    }
    expect(backward).toEqual([...order].reverse());
  });

  it("keeps the second half when page sizes are refreshed", async () => {
    const { result, rerender } = mountViewer("ltr", [2], 2);
    await act(async () => { await result.current.handleNext(); });
    expect(result.current.position).toBe("2R");
    rerender({ pageMetaMap: metaOf([2]), chapterId: "chapter-1" });
    expect(result.current.position).toBe("2R");
  });

  it("splits a spread whose size arrives late", () => {
    const { result, rerender } = mountViewer("ltr", [], 2);
    expect(result.current.position).toBe("2");
    rerender({ pageMetaMap: metaOf([2]), chapterId: "chapter-1" });
    expect(result.current.position).toBe("2L");
  });

  it("starts from the first half with Home and End", async () => {
    const { result } = mountViewer("ltr", [1, 3, 6], 3);
    await act(async () => { await result.current.handleNext(); });
    expect(result.current.position).toBe("3R");
    await press("End");
    expect(result.current.position).toBe("6L");
    await act(async () => { await result.current.handleNext(); });
    expect(result.current.position).toBe("6R");
    await press("Home");
    expect(result.current.position).toBe("1L");
  });

  it("starts from the first half after a chapter, direction or progress change", async () => {
    const { result, rerender } = mountViewer("ltr", [2, 4], 2);
    const goToSecondHalf = async () => {
      await act(async () => { await result.current.handleNext(); });
    };
    await goToSecondHalf();
    expect(result.current.position).toBe("2R");

    act(() => useViewerStore.getState().initPage(4, 6));
    expect(result.current.position).toBe("4L");

    await goToSecondHalf();
    rerender({ pageMetaMap: metaOf([2, 4]), chapterId: "chapter-2" });
    expect(result.current.position).toBe("4L");

    act(() => useViewerStore.getState().setReadingDirection("rtl"));
    expect(result.current.position).toBe("4R");

    act(() => useViewerStore.getState().setReadingMode("double"));
    expect(result.current.position).toBe("4");
  });
});
