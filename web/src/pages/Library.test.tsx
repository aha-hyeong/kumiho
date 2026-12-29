import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useNavigate } from "react-router-dom";
import type { ReactNode } from "react";
import type { Series } from "../types/series";
import { LibraryPage } from "./Library";
import styles from "./Library.module.css";
import { rememberReturnFocus } from "../utils/returnFocus";
import { clearLibrarySeriesCache } from "../utils/librarySeriesCache";

const { mocks, libraryStoreState, authStoreState } = vi.hoisted(() => {
  const libraryGetMock = vi.fn();
  const libraryGetSeriesMock = vi.fn();
  const libraryScanMock = vi.fn();
  const fetchLibrariesMock = vi.fn();
  const triggerRefreshMock = vi.fn();

  return {
    mocks: {
      libraryGetMock,
      libraryGetSeriesMock,
      libraryScanMock,
      fetchLibrariesMock,
      triggerRefreshMock,
    },
    libraryStoreState: {
      libraries: [{ id: "library-1", scan_status: "IDLE" }],
      refreshKey: 0,
      fetchLibraries: fetchLibrariesMock,
      triggerRefresh: triggerRefreshMock,
    },
    authStoreState: {
      user: {
        id: "user-1",
        username: "master",
        nickname: "구미호",
        role: "MASTER",
        can_download: true,
        created_at: "2026-04-10T00:00:00Z",
        updated_at: "2026-04-10T00:00:00Z",
      },
    },
  };
});

type LibraryStoreState = typeof libraryStoreState;
type AuthStoreState = typeof authStoreState;

class MockResizeObserver {
  static instances: MockResizeObserver[] = [];

  private callback: ResizeObserverCallback;

  constructor(callback: ResizeObserverCallback) {
    this.callback = callback;
    MockResizeObserver.instances.push(this);
  }

  observe = vi.fn();
  disconnect = vi.fn();

  trigger() {
    this.callback([], this as unknown as ResizeObserver);
  }
}

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string, options?: Record<string, unknown>) => {
      if (key === "home.library.series_index_nav") {
        return "series index";
      }
      if (key === "home.library.series_index_jump") {
        return `jump ${String(options?.key ?? "")}`;
      }
      if (key === "series.unit.total_volume" || key === "series.unit.total_chapter") {
        return `${key} ${String(options?.count ?? "")}`;
      }
      return key;
    },
  }),
  Trans: ({ i18nKey, count }: { i18nKey?: string; count?: number; components?: Record<string, ReactNode> }) => (
    <span>
      {i18nKey}
      {typeof count === "number" ? ` ${count}` : ""}
    </span>
  ),
}));

vi.mock("../api/client", () => ({
  libraryAPI: {
    get: (...args: unknown[]) => mocks.libraryGetMock(...args),
    getSeries: (...args: unknown[]) => mocks.libraryGetSeriesMock(...args),
    scan: (...args: unknown[]) => mocks.libraryScanMock(...args),
  },
}));

vi.mock("../stores/libraryStore", () => ({
  useLibraryStore: (selector?: (state: LibraryStoreState) => unknown) =>
    selector ? selector(libraryStoreState) : libraryStoreState,
}));

vi.mock("../stores/authStore", () => ({
  useAuthStore: (selector?: (state: AuthStoreState) => unknown) =>
    selector ? selector(authStoreState) : authStoreState,
}));

vi.mock("../components/headers/Header", () => ({
  Header: () => <div data-testid="header" />,
}));

vi.mock("../components/headers/SubHeader", () => ({
  SubHeader: ({ title, rightContent }: { title: ReactNode; rightContent?: ReactNode }) => (
    <header>
      <div>{title}</div>
      {rightContent}
    </header>
  ),
}));

vi.mock("../components/Sidebar", () => ({
  Sidebar: () => null,
}));

vi.mock("../components/SeriesCard", () => ({
  SeriesCard: ({ item, customSubtitle }: { item: Series; customSubtitle?: string }) => (
    <article data-testid="series-card">
      {item.title}
      {customSubtitle && <span data-testid={`series-subtitle-${item.id}`}>{customSubtitle}</span>}
    </article>
  ),
}));

vi.mock("../components/common/Toast", () => ({
  Toast: () => null,
}));

vi.mock("../components/common/LoadingSpinner", () => ({
  LoadingSpinner: () => <div data-testid="loading-spinner" />,
}));

const originalResizeObserver = globalThis.ResizeObserver;
const originalMatchMediaDescriptor = Object.getOwnPropertyDescriptor(window, "matchMedia");
const originalScrollIntoViewDescriptor = Object.getOwnPropertyDescriptor(
  window.HTMLElement.prototype,
  "scrollIntoView",
);
const originalScrollToDescriptor = Object.getOwnPropertyDescriptor(window.HTMLElement.prototype, "scrollTo");
const originalElementScrollToDescriptor = Object.getOwnPropertyDescriptor(window.Element.prototype, "scrollTo");

const createRect = (overrides: Partial<DOMRect> = {}): DOMRect => ({
  x: overrides.x ?? 0,
  y: overrides.y ?? overrides.top ?? 0,
  width: overrides.width ?? 0,
  height: overrides.height ?? 0,
  top: overrides.top ?? 0,
  right: overrides.right ?? 0,
  bottom: overrides.bottom ?? 0,
  left: overrides.left ?? 0,
  toJSON: () => ({}),
});

const setElementScrollMetrics = (
  element: HTMLElement,
  metrics: { clientHeight: number; scrollHeight: number; scrollTop?: number },
) => {
  Object.defineProperty(element, "clientHeight", {
    configurable: true,
    value: metrics.clientHeight,
  });
  Object.defineProperty(element, "scrollHeight", {
    configurable: true,
    value: metrics.scrollHeight,
  });
  Object.defineProperty(element, "scrollTop", {
    configurable: true,
    writable: true,
    value: metrics.scrollTop ?? 0,
  });
};

const seriesFixture: Series[] = [
  {
    id: "series-a",
    library_id: "library-1",
    title: "Alpha",
    path: "/library/Alpha",
    created_at: "2026-04-10T00:00:00Z",
    updated_at: "2026-04-10T00:00:00Z",
  },
  {
    id: "series-b",
    library_id: "library-1",
    title: "Beta",
    path: "/library/Beta",
    created_at: "2026-04-10T00:00:00Z",
    updated_at: "2026-04-10T00:00:00Z",
  },
  {
    id: "series-c",
    library_id: "library-1",
    title: "Cat",
    path: "/library/Cat",
    created_at: "2026-04-10T00:00:00Z",
    updated_at: "2026-04-10T00:00:00Z",
  },
];

const renderLibraryPage = () =>
  render(
    <MemoryRouter initialEntries={["/libraries/library-1"]}>
      <Routes>
        <Route
          path="/libraries/:id"
          element={<LibraryPage />}
        />
      </Routes>
    </MemoryRouter>,
  );

function GoToLibraryTwo() {
  const navigate = useNavigate();
  return (
    <button
      type="button"
      onClick={() => navigate("/libraries/library-2")}
    >
      go-library-2
    </button>
  );
}

const renderLibraryPageWithSwitch = () =>
  render(
    <MemoryRouter initialEntries={["/libraries/library-1"]}>
      <GoToLibraryTwo />
      <Routes>
        <Route
          path="/libraries/:id"
          element={<LibraryPage />}
        />
      </Routes>
    </MemoryRouter>,
  );

describe("LibraryPage series index", () => {
  let defaultRectSpy: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    vi.clearAllMocks();
    clearLibrarySeriesCache();
    libraryStoreState.refreshKey = 0;
    MockResizeObserver.instances = [];
    globalThis.ResizeObserver = MockResizeObserver as unknown as typeof ResizeObserver;

    defaultRectSpy = vi.spyOn(window.HTMLElement.prototype, "getBoundingClientRect");
    defaultRectSpy.mockReturnValue(createRect({ top: 999, bottom: 1019, height: 20 }));

    Object.defineProperty(window.HTMLElement.prototype, "scrollIntoView", {
      configurable: true,
      value: vi.fn(),
    });
    Object.defineProperty(window.HTMLElement.prototype, "scrollTo", {
      configurable: true,
      writable: true,
      value: vi.fn(),
    });
    Object.defineProperty(window.Element.prototype, "scrollTo", {
      configurable: true,
      writable: true,
      value: vi.fn(),
    });

    mocks.fetchLibrariesMock.mockResolvedValue(undefined);
    mocks.libraryGetMock.mockResolvedValue({
      data: {
        id: "library-1",
        name: "테스트",
        paths: ["/library"],
        default_view_mode: "single",
        default_read_direction: "left-to-right",
        default_page_transition: "slide",
        default_epub_render_mode: "flow",
        default_epub_theme: "dark",
        default_epub_spread: "auto",
        default_epub_wheel_direction: "vertical",
        default_epub_keyboard_direction: "default",
        default_epub_click_direction: "default",
        sort_order: 0,
        scan_status: "IDLE",
        last_scan_result: "",
        type: "LOCAL",
      },
    });
    mocks.libraryGetSeriesMock.mockResolvedValue({
      data: {
        series: seriesFixture,
      },
    });
  });

  afterEach(() => {
    defaultRectSpy.mockRestore();
    vi.restoreAllMocks();
    globalThis.ResizeObserver = originalResizeObserver;
    if (originalMatchMediaDescriptor) {
      Object.defineProperty(window, "matchMedia", originalMatchMediaDescriptor);
    } else {
      Reflect.deleteProperty(window, "matchMedia");
    }
    if (originalScrollIntoViewDescriptor) {
      Object.defineProperty(window.HTMLElement.prototype, "scrollIntoView", originalScrollIntoViewDescriptor);
    } else {
      Reflect.deleteProperty(window.HTMLElement.prototype, "scrollIntoView");
    }
    if (originalScrollToDescriptor) {
      Object.defineProperty(window.HTMLElement.prototype, "scrollTo", originalScrollToDescriptor);
    } else {
      Reflect.deleteProperty(window.HTMLElement.prototype, "scrollTo");
    }
    if (originalElementScrollToDescriptor) {
      Object.defineProperty(window.Element.prototype, "scrollTo", originalElementScrollToDescriptor);
    } else {
      Reflect.deleteProperty(window.Element.prototype, "scrollTo");
    }
  });

  it("복귀한 라이브러리에서 직전에 열었던 시리즈 카드를 중앙에 맞춘다", async () => {
    rememberReturnFocus("library", "library-1", "series-b");

    renderLibraryPage();

    await screen.findByText("Beta");
    await waitFor(() => {
      expect(window.HTMLElement.prototype.scrollIntoView).toHaveBeenCalledWith({
        behavior: "smooth",
        block: "center",
      });
    });
  });

  it("동작 줄이기 설정에서는 복귀 카드를 즉시 중앙에 맞춘다", async () => {
    Object.defineProperty(window, "matchMedia", {
      configurable: true,
      value: vi.fn(() => ({ matches: true })),
    });
    rememberReturnFocus("library", "library-1", "series-b");

    renderLibraryPage();

    await screen.findByText("Beta");
    await waitFor(() => {
      expect(window.HTMLElement.prototype.scrollIntoView).toHaveBeenCalledWith({
        behavior: "auto",
        block: "center",
      });
    });
  });

  it("활성 목차 항목이 스크롤 영역 중앙에 오도록 이동한다", async () => {
    renderLibraryPage();

    const targetButton = await screen.findByRole("button", { name: "jump C" });
    const nav = screen.getByRole("navigation", { name: "series index" });
    const scrollArea = nav.firstElementChild as HTMLElement;
    const scrollToMock = vi.fn();

    setElementScrollMetrics(scrollArea, { clientHeight: 100, scrollHeight: 300 });
    Object.defineProperty(scrollArea, "getBoundingClientRect", {
      configurable: true,
      value: vi.fn(() => createRect({ top: 100, bottom: 200, height: 100 })),
    });
    Object.defineProperty(targetButton, "getBoundingClientRect", {
      configurable: true,
      value: vi.fn(() => createRect({ top: 180, bottom: 200, height: 20 })),
    });
    Object.defineProperty(scrollArea, "scrollTo", {
      configurable: true,
      value: scrollToMock,
    });

    await waitFor(() => {
      expect(screen.getByRole("button", { name: "jump A" })).toHaveAttribute("aria-current", "location");
    });
    scrollToMock.mockClear();

    fireEvent.click(targetButton);

    await waitFor(() => {
      expect(scrollToMock).toHaveBeenCalledWith({
        top: 40,
        behavior: "auto",
      });
    });
  });

  it("scrollTo를 지원하지 않으면 scrollTop으로 활성 목차 위치를 맞춘다", async () => {
    renderLibraryPage();

    const targetButton = await screen.findByRole("button", { name: "jump C" });
    const nav = screen.getByRole("navigation", { name: "series index" });
    const scrollArea = nav.firstElementChild as HTMLElement;

    setElementScrollMetrics(scrollArea, { clientHeight: 100, scrollHeight: 300 });
    Object.defineProperty(scrollArea, "getBoundingClientRect", {
      configurable: true,
      value: vi.fn(() => createRect({ top: 100, bottom: 200, height: 100 })),
    });
    Object.defineProperty(targetButton, "getBoundingClientRect", {
      configurable: true,
      value: vi.fn(() => createRect({ top: 180, bottom: 200, height: 20 })),
    });
    Object.defineProperty(scrollArea, "scrollTo", {
      configurable: true,
      value: undefined,
    });

    await waitFor(() => {
      expect(screen.getByRole("button", { name: "jump A" })).toHaveAttribute("aria-current", "location");
    });
    scrollArea.scrollTop = 0;

    fireEvent.click(targetButton);

    await waitFor(() => {
      expect(scrollArea.scrollTop).toBe(40);
    });
  });

  it("목차 스크롤바는 사용자 조작에서만 표시된다", async () => {
    renderLibraryPage();

    await screen.findByRole("button", { name: "jump C" });
    const nav = screen.getByRole("navigation", { name: "series index" });
    const scrollArea = nav.firstElementChild as HTMLElement;

    setElementScrollMetrics(scrollArea, { clientHeight: 100, scrollHeight: 300 });
    MockResizeObserver.instances[0]?.trigger();

    await waitFor(() => {
      expect(nav.querySelector('[aria-hidden="true"]')).toBeInTheDocument();
    });

    fireEvent.mouseEnter(scrollArea);
    expect(nav.querySelector('[aria-hidden="true"]')).not.toHaveClass(styles.seriesIndexScrollbarVisible);

    fireEvent.wheel(scrollArea);

    await waitFor(() => {
      expect(nav.querySelector('[aria-hidden="true"]')).toHaveClass(styles.seriesIndexScrollbarVisible);
    });
  });

  it("시리즈 목록 요청이 실패하면 빈 라이브러리 대신 재시도 안내를 보여준다", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    mocks.libraryGetSeriesMock.mockRejectedValueOnce({ response: { status: 504 } });

    renderLibraryPage();

    expect(await screen.findByRole("alert")).toHaveTextContent("home.library.load_failed");
    expect(screen.queryByText("home.library.empty_series")).not.toBeInTheDocument();
    expect(screen.queryByText(/home\.library\.total_series/)).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /home\.library\.retry/ }));

    expect(await screen.findByText("Beta")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(mocks.libraryGetSeriesMock).toHaveBeenCalledTimes(2);
  });

  it("라이브러리 정보 요청이 404가 아닌 이유로 실패하면 재시도 안내를 보여준다", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    mocks.libraryGetMock.mockRejectedValueOnce(new Error("Network Error"));

    renderLibraryPage();

    expect(await screen.findByRole("alert")).toHaveTextContent("home.library.load_failed");
    expect(screen.queryByText("home.library.not_found")).not.toBeInTheDocument();
  });

  it("다른 라이브러리로 이동한 뒤 시리즈 요청이 실패하면 이전 라이브러리 목록 대신 재시도 안내를 보여준다", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const libraryOne = (await mocks.libraryGetMock()).data;
    mocks.libraryGetMock.mockImplementation((id: string) =>
      Promise.resolve({ data: { ...libraryOne, id, name: id === "library-2" ? "두번째" : "테스트" } }),
    );
    mocks.libraryGetSeriesMock.mockImplementation((id: string) =>
      id === "library-2"
        ? Promise.reject({ response: { status: 504 } })
        : Promise.resolve({ data: { series: seriesFixture } }),
    );

    renderLibraryPageWithSwitch();
    expect(await screen.findByText("Beta")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "go-library-2" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("home.library.load_failed");
    expect(screen.getByText("두번째")).toBeInTheDocument();
    expect(screen.queryByText("Beta")).not.toBeInTheDocument();
  });

  it("다른 라이브러리로 이동한 뒤 시리즈 요청이 404면 찾을 수 없음 화면을 보여준다", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    mocks.libraryGetSeriesMock.mockImplementation((id: string) =>
      id === "library-2"
        ? Promise.reject({ response: { status: 404 } })
        : Promise.resolve({ data: { series: seriesFixture } }),
    );

    renderLibraryPageWithSwitch();
    expect(await screen.findByText("Beta")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "go-library-2" }));

    expect(await screen.findByText("home.library.not_found")).toBeInTheDocument();
    expect(screen.queryByText("Beta")).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("이동 직후 갱신이 겹쳐 초기 요청이 취소돼도 이전 라이브러리 목록을 남기지 않는다", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    mocks.libraryGetSeriesMock.mockImplementation((id: string) =>
      id === "library-2"
        ? Promise.reject({ response: { status: 504 } })
        : Promise.resolve({ data: { series: seriesFixture } }),
    );

    const view = renderLibraryPageWithSwitch();
    expect(await screen.findByText("Beta")).toBeInTheDocument();

    // 이동 직후, 초기 요청 타이머가 돌기 전에 스캔 폴링 같은 갱신(refreshKey)이 들어온다.
    fireEvent.click(screen.getByRole("button", { name: "go-library-2" }));
    act(() => {
      libraryStoreState.refreshKey += 1;
      view.rerender(
        <MemoryRouter initialEntries={["/libraries/library-1"]}>
          <GoToLibraryTwo />
          <Routes>
            <Route
              path="/libraries/:id"
              element={<LibraryPage />}
            />
          </Routes>
        </MemoryRouter>,
      );
    });

    expect(await screen.findByRole("alert")).toHaveTextContent("home.library.load_failed");
    expect(screen.queryByText("Beta")).not.toBeInTheDocument();
  });

  it("이동 전에 시작한 스캔이 끝나도 이전 라이브러리 목록으로 덮어쓰지 않는다", async () => {
    let finishScan: () => void = () => {};
    mocks.libraryScanMock.mockReturnValue(
      new Promise<void>((resolve) => {
        finishScan = resolve;
      }),
    );
    const libraryOne = (await mocks.libraryGetMock()).data;
    mocks.libraryGetMock.mockImplementation((id: string) =>
      Promise.resolve({ data: { ...libraryOne, id, name: id === "library-2" ? "두번째" : "테스트" } }),
    );
    mocks.libraryGetSeriesMock.mockImplementation((id: string) =>
      Promise.resolve({
        data: {
          series:
            id === "library-2"
              ? [{ ...seriesFixture[0], id: "series-d", library_id: "library-2", title: "Delta" }]
              : seriesFixture,
        },
      }),
    );

    renderLibraryPageWithSwitch();
    expect(await screen.findByText("Beta")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /home\.library\.scan/ }));
    await waitFor(() => expect(mocks.libraryScanMock).toHaveBeenCalledWith("library-1"));

    fireEvent.click(screen.getByRole("button", { name: "go-library-2" }));
    expect(await screen.findByText("Delta")).toBeInTheDocument();
    mocks.libraryGetMock.mockClear();
    mocks.libraryGetSeriesMock.mockClear();

    await act(async () => {
      finishScan();
    });
    await waitFor(() => expect(mocks.triggerRefreshMock).toHaveBeenCalled());

    expect(mocks.libraryGetSeriesMock).not.toHaveBeenCalledWith("library-1");
    expect(mocks.libraryGetMock).not.toHaveBeenCalledWith("library-1");
    expect(screen.getByText("Delta")).toBeInTheDocument();
    expect(screen.getByText("두번째")).toBeInTheDocument();
    expect(screen.queryByText("Beta")).not.toBeInTheDocument();
  });

  it("라이브러리가 없으면(404) 기존처럼 찾을 수 없음 화면을 보여준다", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    mocks.libraryGetMock.mockRejectedValueOnce({ response: { status: 404 } });

    renderLibraryPage();

    expect(await screen.findByText("home.library.not_found")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("중첩 경로가 있어도 시리즈 카드에는 권/화 수를 우선 표시한다", async () => {
    mocks.libraryGetSeriesMock.mockResolvedValueOnce({
      data: {
        series: [
          {
            id: "nested-series",
            library_id: "library-1",
            title: "가면라이더",
            path: "/library/1.단편/[ ㄱ ]/가면라이더",
            display_unit: "volume",
            volume_count: 3,
            chapter_count: 12,
            created_at: "2026-04-10T00:00:00Z",
            updated_at: "2026-04-10T00:00:00Z",
          },
        ],
      },
    });

    renderLibraryPage();

    expect(await screen.findByTestId("series-subtitle-nested-series")).toHaveTextContent("series.unit.total_volume 3");
    expect(screen.getByTestId("series-subtitle-nested-series")).not.toHaveTextContent("1.단편 / [ ㄱ ]");
  });

  it("대규모 라이브러리는 초기 120개만 렌더링하고 초성 점프 시 해당 그룹까지 확장한다", async () => {
    const manySeries: Series[] = [];
    for (let i = 0; i < 150; i++) {
      manySeries.push({
        id: `en-${i}`,
        library_id: "library-1",
        title: `Alpha ${String(i).padStart(3, "0")}`,
        path: `/library/en-${i}`,
        created_at: "2026-04-10T00:00:00Z",
        updated_at: "2026-04-10T00:00:00Z",
      });
    }
    for (let i = 0; i < 50; i++) {
      manySeries.push({
        id: `ko-${i}`,
        library_id: "library-1",
        title: `가나다 ${String(i).padStart(3, "0")}`,
        path: `/library/ko-${i}`,
        created_at: "2026-04-10T00:00:00Z",
        updated_at: "2026-04-10T00:00:00Z",
      });
    }
    mocks.libraryGetSeriesMock.mockResolvedValueOnce({ data: { series: manySeries } });

    renderLibraryPage();

    expect(await screen.findByText("Alpha 000")).toBeInTheDocument();
    expect(screen.getAllByTestId("series-card")).toHaveLength(120);
    expect(screen.queryByText("가나다 000")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "jump ㄱ" }));

    expect(await screen.findByText("가나다 000")).toBeInTheDocument();
  });

  it("영문+한글 혼합 대규모 목록에서 뒤로가기 시 그룹 순서 기준으로 보던 카드로 복원한다", async () => {
    const scrollIntoViewMock = vi.fn();
    Object.defineProperty(window.HTMLElement.prototype, "scrollIntoView", {
      configurable: true,
      value: scrollIntoViewMock,
    });

    const mixedSeries: Series[] = [];
    for (let i = 0; i < 150; i++) {
      mixedSeries.push({
        id: `en-${i}`,
        library_id: "library-1",
        title: `Alpha ${String(i).padStart(3, "0")}`,
        path: `/library/en-${i}`,
        created_at: "2026-04-10T00:00:00Z",
        updated_at: "2026-04-10T00:00:00Z",
      });
    }
    for (let i = 0; i < 150; i++) {
      mixedSeries.push({
        id: `ko-${i}`,
        library_id: "library-1",
        title: `가나다 ${String(i).padStart(3, "0")}`,
        path: `/library/ko-${i}`,
        created_at: "2026-04-10T00:00:00Z",
        updated_at: "2026-04-10T00:00:00Z",
      });
    }
    mocks.libraryGetSeriesMock.mockResolvedValueOnce({ data: { series: mixedSeries } });
    rememberReturnFocus("library", "library-1", "ko-100");

    renderLibraryPage();

    expect(await screen.findByText("가나다 100")).toBeInTheDocument();
    await waitFor(() => expect(scrollIntoViewMock).toHaveBeenCalled());
  });

  it("재방문 시 ETag 304 응답을 받으면 캐시된 목록을 유지하고 If-None-Match를 전송한다", async () => {
    mocks.libraryGetSeriesMock
      .mockResolvedValueOnce({
        status: 200,
        headers: { etag: '"etag-v1"' },
        data: {
          series: [
            {
              id: "cached-1",
              library_id: "library-1",
              title: "캐시된 시리즈",
              path: "/library/cached-1",
              created_at: "2026-04-10T00:00:00Z",
              updated_at: "2026-04-10T00:00:00Z",
            },
          ],
        },
      })
      .mockResolvedValueOnce({
        status: 304,
        headers: { etag: '"etag-v1"' },
        data: "",
      });

    const firstRender = renderLibraryPage();
    expect(await screen.findByText("캐시된 시리즈")).toBeInTheDocument();
    firstRender.unmount();

    renderLibraryPage();
    expect(await screen.findByText("캐시된 시리즈")).toBeInTheDocument();
    await waitFor(() =>
      expect(mocks.libraryGetSeriesMock).toHaveBeenLastCalledWith("library-1", { etag: '"etag-v1"' }),
    );
    expect(screen.getByText("캐시된 시리즈")).toBeInTheDocument();
  });

  it("재방문 시 403 오류면 캐시와 목록을 비우고 재시도 안내를 표시한다", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    mocks.libraryGetSeriesMock
      .mockResolvedValueOnce({
        status: 200,
        headers: { etag: '"etag-403"' },
        data: {
          series: [
            {
              id: "secret-1",
              library_id: "library-1",
              title: "권한 회수 대상",
              path: "/library/secret-1",
              created_at: "2026-04-10T00:00:00Z",
              updated_at: "2026-04-10T00:00:00Z",
            },
          ],
        },
      })
      .mockRejectedValueOnce({ response: { status: 403 } });

    const firstRender = renderLibraryPage();
    expect(await screen.findByText("권한 회수 대상")).toBeInTheDocument();
    firstRender.unmount();

    renderLibraryPage();
    expect(await screen.findByRole("alert")).toHaveTextContent("home.library.load_failed");
    expect(screen.queryByText("권한 회수 대상")).not.toBeInTheDocument();
  });
});
