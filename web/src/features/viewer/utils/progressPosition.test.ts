import { afterEach, describe, expect, it } from "vitest";
import { getViewportAnchorPage, getViewportAnchorPosition } from "./progressPosition";

const PAGE_HEIGHT = 1000;
const TOTAL_PAGES = 5;
const CONTENT_TOP = 60;

// 높이 1000px인 쪽 다섯 개를 이어 붙이고, 3쪽의 위쪽 끝을 화면 경계에서 pageThreeTop만큼 떨어뜨린다.
function layout(pageThreeTop: number) {
  const rect = (top: number, height: number) => ({ top, bottom: top + height, height }) as DOMRect;
  for (let page = 1; page <= TOTAL_PAGES; page += 1) {
    const el = document.createElement("div");
    el.id = `page-${page}`;
    el.getBoundingClientRect = () => rect(CONTENT_TOP + pageThreeTop + (page - 3) * PAGE_HEIGHT, PAGE_HEIGHT);
    document.body.append(el);
  }
  const content = document.createElement("div");
  content.getBoundingClientRect = () => rect(CONTENT_TOP, 800);
  Object.defineProperties(content, {
    scrollTop: { value: 2 * PAGE_HEIGHT - Math.round(pageThreeTop) },
    clientHeight: { value: 800 },
    scrollHeight: { value: TOTAL_PAGES * PAGE_HEIGHT },
  });
  return content;
}

afterEach(() => { document.body.replaceChildren(); });

describe("getViewportAnchorPage", () => {
  it.each([
    ["exactly at the top edge", 0, 3],
    ["just above the edge after rounding", -0.44, 3],
    ["just below the edge after rounding", 0.44, 3],
    ["scrolled into the page", -500, 3],
    ["the previous page is still visible", 30, 2],
    ["only a rounding leftover of the page is visible", -999.6, 4],
  ])("%s", (_name, pageThreeTop, expected) => {
    expect(getViewportAnchorPage(layout(pageThreeTop), TOTAL_PAGES, 1)).toBe(expected);
  });

  it("reports no offset for a page aligned with a rounding error", () => {
    expect(getViewportAnchorPosition(layout(0.44), TOTAL_PAGES, 1)).toEqual({ anchorPage: 3, offsetRatio: 0 });
  });
});
