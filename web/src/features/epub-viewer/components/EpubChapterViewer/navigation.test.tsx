import { createRef } from "react";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { EpubChapterViewer, type EpubChapterViewerHandles } from ".";
import type { EpubViewerSettings } from "../../../../stores/epubViewerStore";

const epub = vi.hoisted(() => ({ rendition: null as unknown as Record<string, ReturnType<typeof vi.fn>> }));

vi.mock("epubjs", () => ({
  default: () => {
    const location = { start: { cfi: "epubcfi(/6/2!/4/2)", index: 0, percentage: 0, displayed: { page: 1, total: 5 } } };
    epub.rendition = {
      on: vi.fn(),
      off: vi.fn(),
      display: vi.fn().mockResolvedValue(undefined),
      next: vi.fn(),
      prev: vi.fn(),
      resize: vi.fn(),
      spread: vi.fn(),
      destroy: vi.fn(),
      getContents: vi.fn(() => []),
      currentLocation: vi.fn(() => location),
    };
    Object.assign(epub.rendition, {
      hooks: { content: { register: vi.fn(), deregister: vi.fn() } },
      themes: { default: vi.fn(), register: vi.fn(), select: vi.fn(), override: vi.fn(), fontSize: vi.fn() },
    });
    return {
      renderTo: () => epub.rendition,
      ready: new Promise(() => {}),
      spine: { spineItems: [{ href: "1.xhtml" }, { href: "2.xhtml" }], get: vi.fn() },
      locations: { length: () => 0 },
      destroy: vi.fn(),
    };
  },
}));

const settings: EpubViewerSettings = {
  fontSize: 100,
  fontFamily: "original",
  lineHeight: 1.6,
  theme: "light",
  renderMode: "auto",
  flow: "paginated",
  spread: "auto",
  wheelDirection: "down",
  keyboardDirection: "right",
  clickDirection: "right",
};

beforeEach(() => {
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  });
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("EpubChapterViewer navigation while a page turn is running", () => {
  it.each(["next", "prev"] as const)("does not report the edge of the book for an extra %s", async (action) => {
    const ref = createRef<EpubChapterViewerHandles>();
    render(
      <EpubChapterViewer
        ref={ref}
        epubUrl="/book.epub"
        chapterId="chapter-1"
        chapterTitle="Book"
        chapterPage={1}
        chapterTotal={5}
        isUIVisible={false}
        settings={settings}
      />,
    );
    await waitFor(() => expect(ref.current).not.toBeNull());

    let finishTurn!: () => void;
    epub.rendition[action].mockReturnValue(new Promise<void>((resolve) => { finishTurn = resolve; }));

    let firstTurn!: Promise<boolean>;
    act(() => { firstTurn = ref.current![action](); });
    await expect(ref.current![action]()).resolves.toBe(true);
    expect(epub.rendition[action]).toHaveBeenCalledTimes(1);

    await act(async () => {
      finishTurn();
      await firstTurn;
    });
    // Nothing moved, so a turn that really ran still reports the edge.
    await expect(firstTurn).resolves.toBe(false);
  });
});
