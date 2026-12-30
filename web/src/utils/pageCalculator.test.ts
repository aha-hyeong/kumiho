import { describe, expect, it } from "vitest";
import {
  getDisplayPages,
  getInitialSubPage,
  getNextNavState,
  getNextTargetPage,
  getPrevNavState,
  getPrevTargetPage,
} from "./pageCalculator";
import type { PageMeta } from "../features/viewer/types";

const createPageMeta = (pageNumber: number, isWide: boolean): PageMeta => ({
  pageNumber,
  isWide,
  width: isWide ? 2600 : 1200,
  height: 1600,
});

const createPageMetaMap = (widePages: number[]): Map<number, PageMeta> =>
  new Map(widePages.map((page) => [page, createPageMeta(page, true)]));

describe("pageCalculator split navigation", () => {
  it("returns null for non-wide page initial subPage", () => {
    const pageMetaMap = createPageMetaMap([]);
    expect(getInitialSubPage(1, pageMetaMap, "ltr")).toBeNull();
  });

  it("returns first subPage based on reading direction for wide page", () => {
    const pageMetaMap = createPageMetaMap([2]);
    expect(getInitialSubPage(2, pageMetaMap, "ltr")).toBe("left");
    expect(getInitialSubPage(2, pageMetaMap, "rtl")).toBe("right");
  });

  it("moves within wide page first on next navigation", () => {
    const pageMetaMap = createPageMetaMap([2]);
    expect(getNextNavState(2, 5, "left", pageMetaMap, "ltr")).toEqual({
      page: 2,
      subPage: "right",
    });
    expect(getNextNavState(2, 5, "right", pageMetaMap, "rtl")).toEqual({
      page: 2,
      subPage: "left",
    });
  });

  it("returns null on chapter end in next navigation", () => {
    const pageMetaMap = createPageMetaMap([3]);
    expect(getNextNavState(3, 3, "right", pageMetaMap, "ltr")).toBeNull();
  });

  it("sets initial subPage when entering next wide page", () => {
    const pageMetaMap = createPageMetaMap([3]);
    expect(getNextNavState(2, 5, null, pageMetaMap, "ltr")).toEqual({
      page: 3,
      subPage: "left",
    });
    expect(getNextNavState(2, 5, null, pageMetaMap, "rtl")).toEqual({
      page: 3,
      subPage: "right",
    });
  });

  it("moves within wide page first on previous navigation", () => {
    const pageMetaMap = createPageMetaMap([2]);
    expect(getPrevNavState(2, "right", pageMetaMap, "ltr")).toEqual({
      page: 2,
      subPage: "left",
    });
    expect(getPrevNavState(2, "left", pageMetaMap, "rtl")).toEqual({
      page: 2,
      subPage: "right",
    });
  });

  it("returns null on chapter start in previous navigation", () => {
    const pageMetaMap = createPageMetaMap([1]);
    expect(getPrevNavState(1, "left", pageMetaMap, "ltr")).toBeNull();
  });

  it("sets last subPage when entering previous wide page", () => {
    const pageMetaMap = createPageMetaMap([2]);
    expect(getPrevNavState(3, null, pageMetaMap, "ltr")).toEqual({
      page: 2,
      subPage: "right",
    });
    expect(getPrevNavState(3, null, pageMetaMap, "rtl")).toEqual({
      page: 2,
      subPage: "left",
    });
  });
});

describe("pageCalculator double page navigation", () => {
  const TOTAL_PAGES = 10;
  const allPages = Array.from({ length: TOTAL_PAGES }, (_, index) => index + 1);
  const layoutOf = (widePages: number[], pageOffset: number) => ({
    totalPages: TOTAL_PAGES,
    readingMode: "double" as const,
    pageOffset,
    pageMetaMap: createPageMetaMap(widePages),
  });
  const walk = (widePages: number[], pageOffset: number, startPage: number, direction: "next" | "prev") => {
    const layout = layoutOf(widePages, pageOffset);
    const screens: number[][] = [];
    let currentPage = startPage;
    for (let guard = 0; guard < TOTAL_PAGES * 2; guard += 1) {
      const screen = getDisplayPages({ ...layout, currentPage });
      screens.push(screen);
      if (direction === "next" ? screen.includes(TOTAL_PAGES) : screen.includes(1)) break;
      currentPage = (direction === "next" ? getNextTargetPage : getPrevTargetPage)({ ...layout, currentPage });
    }
    return screens;
  };

  it("shows the page between two spreads instead of jumping over it", () => {
    expect(walk([4, 7], 1, 1, "next")).toEqual([[1], [2, 3], [4], [5], [6], [7], [8, 9], [10]]);
    expect(walk([5, 8], 0, 1, "next")).toEqual([[1, 2], [3, 4], [5], [6], [7], [8], [9, 10]]);
  });

  it("shows every page once in both directions for up to three spreads", () => {
    const patterns: number[][] = [[]];
    for (const a of allPages) {
      patterns.push([a]);
      for (const b of allPages.filter((page) => page > a)) {
        patterns.push([a, b]);
        for (const c of allPages.filter((page) => page > b)) patterns.push([a, b, c]);
      }
    }

    for (const widePages of patterns) {
      for (const pageOffset of [0, 1]) {
        const label = `spreads ${widePages.join(",") || "none"}, offset ${pageOffset}`;
        const forward = walk(widePages, pageOffset, 1, "next");
        const backward = walk(widePages, pageOffset, TOTAL_PAGES, "prev");
        expect(forward.flat(), label).toEqual(allPages);
        expect([...backward].reverse(), label).toEqual(forward);
      }
    }
  });

  it("anchors the last screen on the last page so that progress reaches the end", () => {
    for (const pageOffset of [0, 1]) {
      const layout = layoutOf([], pageOffset);
      for (const currentPage of allPages) {
        const next = getNextTargetPage({ ...layout, currentPage });
        if (next === -1) continue;
        const reachesEnd = getDisplayPages({ ...layout, currentPage: next }).includes(TOTAL_PAGES);
        expect(next === TOTAL_PAGES, `page ${currentPage}, offset ${pageOffset}`).toBe(reachesEnd);
      }
    }
  });

  it("stays inside the chapter at both ends", () => {
    const layout = layoutOf([], 0);
    expect(getNextTargetPage({ ...layout, currentPage: 10 })).toBe(-1);
    expect(getNextTargetPage({ ...layout, currentPage: 9 })).toBe(10);
    expect(getPrevTargetPage({ ...layout, currentPage: 1 })).toBe(-1);
    expect(getPrevTargetPage({ ...layout, currentPage: 2 })).toBe(1);
  });

  it("moves by one page outside double mode", () => {
    const layout = { ...layoutOf([], 0), readingMode: "single" as const };
    expect(getNextTargetPage({ ...layout, currentPage: 3 })).toBe(4);
    expect(getPrevTargetPage({ ...layout, currentPage: 3 })).toBe(2);
  });
});
