import { describe, it, expect, vi, beforeEach } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { SeriesCard } from "./SeriesCard";

const { mocks } = vi.hoisted(() => {
  const navigateMock = vi.fn();
  const bootstrapAndPlayMock = vi.fn();
  const volumeGetProgressMock = vi.fn();
  const volumeFindFirstChapterRecursivelyMock = vi.fn();
  const seriesGetProgressMock = vi.fn();
  const seriesGetChaptersMock = vi.fn();
  const seriesUpdateMock = vi.fn();
  const setIncognitoMock = vi.fn();

  return {
    mocks: {
      navigateMock,
      bootstrapAndPlayMock,
      volumeGetProgressMock,
      volumeFindFirstChapterRecursivelyMock,
      seriesGetProgressMock,
      seriesGetChaptersMock,
      seriesUpdateMock,
      setIncognitoMock,
    },
  };
});

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string) => key,
  }),
}));

vi.mock("react-router-dom", async () => {
  const actual = await vi.importActual<typeof import("react-router-dom")>("react-router-dom");
  return {
    ...actual,
    useNavigate: () => mocks.navigateMock,
    useLocation: () => ({ pathname: "/series/series-1", search: "" }),
  };
});

vi.mock("../api/client", () => ({
  volumeAPI: {
    getProgress: (...args: unknown[]) => mocks.volumeGetProgressMock(...args),
    findFirstChapterRecursively: (...args: unknown[]) => mocks.volumeFindFirstChapterRecursivelyMock(...args),
  },
  seriesAPI: {
    getProgress: (...args: unknown[]) => mocks.seriesGetProgressMock(...args),
    getChapters: (...args: unknown[]) => mocks.seriesGetChaptersMock(...args),
    update: (...args: unknown[]) => mocks.seriesUpdateMock(...args),
  },
  chapterAPI: {
    markComplete: vi.fn(),
    deleteProgress: vi.fn(),
  },
}));

vi.mock("../stores/viewerStore", () => ({
  useViewerStore: () => mocks.setIncognitoMock,
}));

vi.mock("../stores/audioPlayerStore", () => ({
  useAudioPlayerStore: {
    getState: () => ({
      bootstrapAndPlay: mocks.bootstrapAndPlayMock,
    }),
  },
}));

vi.mock("./modals/AlertModal", () => ({
  AlertModal: () => null,
}));

const thumbnailSeries = {
  id: "thumbnail-series", library_id: "library-1", title: "카드 제목",
  path: "/books/series", thumbnail_url: "/cover.jpg",
  created_at: "2026-03-21T00:00:00Z", updated_at: "2026-03-21T00:00:00Z",
};

describe("SeriesCard thumbnail", () => {
  it("keeps the card and loaded image nodes through progress updates", () => {
    const view = render(<SeriesCard item={thumbnailSeries} progress={10} progressStyle="overlay" />);
    const card = screen.getByText("카드 제목").closest('[role="button"]');
    const image = view.container.querySelector("img")!;
    const cardClass = card!.className;
    fireEvent.load(image);
    view.rerender(<SeriesCard item={{ ...thumbnailSeries, created_at: "2026-03-22T00:00:00Z", updated_at: "2026-03-22T00:00:00Z" }} progress={42} progressStyle="overlay" />);
    expect(screen.getByText("카드 제목").closest('[role="button"]')).toBe(card);
    expect(card!.className).toBe(cardClass);
    expect(view.container.querySelector("img")).toBe(image);
    expect(view.container.querySelector('[data-thumbnail-state="loaded"]')).not.toBeNull();
    expect(screen.getByText("42%")).toBeInTheDocument();
  });

  it("reloads only the image when the backend thumbnail version changes", () => {
    const view = render(<SeriesCard item={{ ...thumbnailSeries, thumbnail_url: "/cover.jpg?t=1" }} />);
    const card = screen.getByText("카드 제목").closest('[role="button"]');
    const oldImage = view.container.querySelector("img")!;
    fireEvent.load(oldImage);
    view.rerender(<SeriesCard item={{ ...thumbnailSeries, thumbnail_url: "/cover.jpg?t=2" }} />);
    const newImage = view.container.querySelector("img")!;
    expect(newImage).not.toBe(oldImage);
    expect(newImage).toHaveAttribute("src", "/cover.jpg?t=2");
    expect(view.container.querySelector('[data-thumbnail-state="loading"]')).not.toBeNull();
    expect(screen.getByText("카드 제목").closest('[role="button"]')).toBe(card);
    fireEvent.load(newImage);
    expect(view.container.querySelector('[data-thumbnail-state="loaded"]')).not.toBeNull();
  });

  it("keeps a normal volume thumbnail loaded through metadata and progress changes", () => {
    const volume = {
      id: "volume-1", series_id: "series-1", volume_number: 1, title: "일반 볼륨", is_bookmarked: false,
      path: "/books/volume-1", created_at: "2026-03-21T00:00:00Z", updated_at: "2026-03-21T00:00:00Z",
      thumbnail_url: "/api/v1/volumes/volume-1/thumbnail?t=db-1-7",
    };
    const view = render(<SeriesCard type="volume" item={volume} progress={10} progressStyle="overlay" />);
    const card = screen.getByText("일반 볼륨").closest('[role="button"]');
    const image = view.container.querySelector("img")!;
    const thumbnail = image.parentElement;
    fireEvent.load(image);
    view.rerender(<SeriesCard type="volume" item={{ ...volume, title: "수정한 제목", description: "수정한 설명", updated_at: "2026-03-22T00:00:00Z" }} progress={42} progressStyle="overlay" />);
    expect(screen.getByText("수정한 제목").closest('[role="button"]')).toBe(card);
    expect(view.container.querySelector("img")).toBe(image);
    expect(image.parentElement).toBe(thumbnail);
    expect(image).toHaveAttribute("src", volume.thumbnail_url);
    expect(thumbnail).toHaveAttribute("data-thumbnail-state", "loaded");
    expect(view.container.querySelector("[data-thumbnail-placeholder]")).toBeNull();
    expect(screen.getByText("42%")).toBeInTheDocument();
  });

  it("requests a fresh normal volume thumbnail after real thumbnail content changes", () => {
    const volume = {
      id: "volume-1", series_id: "series-1", volume_number: 1, title: "일반 볼륨", is_bookmarked: false,
      path: "/books/volume-1", created_at: "2026-03-21T00:00:00Z", updated_at: "2026-03-21T00:00:00Z",
      thumbnail_url: "/api/v1/volumes/volume-1/thumbnail?t=db-1-7",
    };
    const view = render(<SeriesCard type="volume" item={volume} />);
    const card = screen.getByText("일반 볼륨").closest('[role="button"]');
    const oldImage = view.container.querySelector("img")!;
    fireEvent.load(oldImage);
    view.rerender(<SeriesCard type="volume" item={{ ...volume, updated_at: "2026-03-22T00:00:00Z", thumbnail_url: "/api/v1/volumes/volume-1/thumbnail?t=db-2-7" }} />);
    const newImage = view.container.querySelector("img")!;
    expect(newImage).not.toBe(oldImage);
    expect(newImage).toHaveAttribute("src", "/api/v1/volumes/volume-1/thumbnail?t=db-2-7");
    expect(view.container.querySelector('[data-thumbnail-state="loading"]')).not.toBeNull();
    expect(screen.getByText("일반 볼륨").closest('[role="button"]')).toBe(card);
    fireEvent.load(newImage);
    expect(view.container.querySelector('[data-thumbnail-state="loaded"]')).not.toBeNull();
  });

  it("retries a new thumbnail source without remounting the card and ignores the old image", () => {
    const view = render(<SeriesCard item={thumbnailSeries} />);
    const card = screen.getByText("카드 제목").closest('[role="button"]');
    const oldImage = view.container.querySelector("img")!;
    fireEvent.error(oldImage);
    view.rerender(<SeriesCard item={{ ...thumbnailSeries, thumbnail_url: "/replacement.jpg" }} />);
    const newImage = view.container.querySelector("img")!;
    expect(newImage).not.toBe(oldImage);
    fireEvent.load(oldImage);
    expect(view.container.querySelector('[data-thumbnail-state="loading"]')).not.toBeNull();
    fireEvent.load(newImage);
    expect(view.container.querySelector('[data-thumbnail-state="loaded"]')).not.toBeNull();
    expect(screen.getByText("카드 제목").closest('[role="button"]')).toBe(card);
  });

  it.each(["/books/book.pdf", "/books/book.zip", "/books/book.txt"])("keeps the existing no-cover fallback for %s", (path) => {
    const { container } = render(<SeriesCard item={{ ...thumbnailSeries, path, thumbnail_url: undefined }} />);
    const thumbnail = container.querySelector('[data-thumbnail-state="unavailable"]');
    expect(thumbnail).not.toBeNull();
    expect(thumbnail).not.toHaveTextContent("카드 제목");
    expect(thumbnail?.querySelector("svg, img")).not.toBeNull();
  });
  it.each([640, 0])("settles an already-complete cached image with naturalWidth %s", (naturalWidth) => {
    const complete = vi.spyOn(HTMLImageElement.prototype, "complete", "get").mockReturnValue(true);
    const width = vi.spyOn(HTMLImageElement.prototype, "naturalWidth", "get").mockReturnValue(naturalWidth);
    try {
      const { container } = render(<SeriesCard item={thumbnailSeries} />);
      expect(container.querySelector(`[data-thumbnail-state="${naturalWidth ? "loaded" : "error"}"]`)).not.toBeNull();
    } finally {
      complete.mockRestore();
      width.mockRestore();
    }
  });
  it("retains the audiobook contain cover and blur backdrop only after loading", () => {
    const { container } = render(<SeriesCard item={{ ...thumbnailSeries, library_type: "audiobook" }} />);
    const image = container.querySelector("img")!;
    expect(image.className).toContain("seriesThumbnailContain");
    expect(container.querySelector('[data-thumbnail-backdrop]')).not.toBeNull();
    expect(container.querySelector('[data-thumbnail-backdrop]')!.className).not.toContain("loaded");
    expect((container.querySelector('[data-thumbnail-backdrop]') as HTMLElement).style.backgroundImage).toBe("");
    fireEvent.load(image);
    expect(container.querySelector('[data-thumbnail-backdrop]')!.className).toContain("loaded");
    expect(container.querySelector('[data-thumbnail-backdrop]')).toHaveStyle({ backgroundImage: `url("${image.getAttribute("src")}")` });
    fireEvent.error(image);
    expect(container.querySelector('[data-thumbnail-backdrop]')).toBeNull();
    expect(container.querySelector('img[src="/audio-kumiho.png"]')).not.toBeNull();
  });
  it("removes a failed image and keeps a neutral placeholder without a title", () => {
    const { container } = render(<SeriesCard item={thumbnailSeries} />);
    fireEvent.error(container.querySelector("img")!);
    const thumbnail = container.querySelector('[data-thumbnail-state="error"]');
    expect(thumbnail).not.toBeNull();
    expect(thumbnail?.querySelector("img")).toBeNull();
    expect(thumbnail).not.toHaveTextContent("카드 제목");
    expect(thumbnail?.querySelector("svg")).not.toBeNull();
    expect(screen.getAllByText("카드 제목")).toHaveLength(1);
  });
  it("reveals only the thumbnail after a successful image load", () => {
    const { container } = render(<SeriesCard item={thumbnailSeries} />);
    const card = screen.getByText("카드 제목").closest('[role="button"]');
    const image = container.querySelector("img")!;
    fireEvent.load(image);
    expect(container.querySelector('[data-thumbnail-state="loaded"]')).not.toBeNull();
    expect(image.className).toContain("loaded");
    expect(container.querySelector('[data-thumbnail-placeholder]')).toBeNull();
    expect(screen.getByText("카드 제목").closest('[role="button"]')).toBe(card);
  });
  it("does not repeat the card title in the loading image", () => {
    const { container } = render(
      <SeriesCard item={thumbnailSeries} />,
    );
    expect(container.querySelector("img")).toHaveAttribute("alt", "");
    expect(screen.getAllByText("카드 제목")).toHaveLength(1);
    expect(container.querySelector('[data-thumbnail-state="loading"]')).not.toBeNull();
  });
});

describe("SeriesCard audiobook bootstrap guard", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.bootstrapAndPlayMock.mockResolvedValue({ ok: true });
    mocks.volumeGetProgressMock.mockResolvedValue({ data: { progress_list: [] } });
    mocks.volumeFindFirstChapterRecursivelyMock.mockResolvedValue(null);
    mocks.seriesGetProgressMock.mockResolvedValue({ data: { progress: null } });
    mocks.seriesGetChaptersMock.mockResolvedValue({ data: { chapters: [] } });
  });

  it("일반 도서 볼륨은 has_audio=true 여도 오디오 부트스트랩을 호출하지 않는다", async () => {
    mocks.volumeGetProgressMock.mockResolvedValue({
      data: {
        progress_list: [{ chapter_id: "chapter-14", updated_at: "2026-03-21T00:00:00Z" }],
      },
    });

    render(
      <SeriesCard
        type="volume"
        item={{
          id: "volume-1",
          series_id: "series-1",
          title: "볼륨 1",
          volume_number: 1,
          path: "/books/volume-1.zip",
          has_audio: true,
          library_type: "book",
          chapter_count: 10,
          created_at: "2026-03-21T00:00:00Z",
          is_bookmarked: false,
        }}
      />,
    );

    fireEvent.click(screen.getByTitle("series.action.read_now"));

    await waitFor(() => {
      expect(mocks.navigateMock).toHaveBeenCalledWith("/viewer/chapter-14", {
        state: { from: "/series/series-1" },
      });
    });
    expect(mocks.bootstrapAndPlayMock).not.toHaveBeenCalled();
  });

  it("오디오북 시리즈는 오디오 부트스트랩을 호출한다", async () => {
    render(
      <SeriesCard
        type="series"
        item={{
          id: "series-audio",
          library_id: "library-1",
          title: "오디오북 시리즈",
          path: "/audio/book",
          library_type: "audiobook",
          has_audio: true,
          created_at: "2026-03-21T00:00:00Z",
          updated_at: "2026-03-21T00:00:00Z",
        }}
      />,
    );

    fireEvent.click(screen.getByTitle("series.action.read_now"));

    await waitFor(() => {
      expect(mocks.bootstrapAndPlayMock).toHaveBeenCalledWith({
        source: "series",
        seriesId: "series-audio",
        series: expect.objectContaining({
          id: "series-audio",
          library_type: "audiobook",
        }),
      });
    });
  });

  it("일반 도서 볼륨은 has_audio=true 여도 오디오북 썸네일 레이아웃을 사용하지 않는다", () => {
    const { container } = render(
      <SeriesCard
        type="volume"
        item={{
          id: "volume-2",
          series_id: "series-1",
          title: "볼륨 2",
          volume_number: 2,
          path: "/books/volume-2.zip",
          thumbnail_url: "/api/v1/volumes/volume-2/thumbnail",
          has_audio: true,
          library_type: "book",
          chapter_count: 8,
          created_at: "2026-03-21T00:00:00Z",
          updated_at: "2026-03-21T00:00:00Z",
          is_bookmarked: false,
        }}
      />,
    );

    const images = container.querySelectorAll("img");
    expect(images.length).toBe(1);
    expect(container.querySelector('img[aria-hidden="true"]')).toBeNull();
    expect(images[0]).toHaveAttribute("alt", "");
  });

  it("오디오북 시리즈는 메타 영역에 음표 아이콘을 유지한다", () => {
    const { queryByTestId } = render(
      <SeriesCard
        type="series"
        item={{
          id: "series-audio-icon",
          library_id: "library-1",
          title: "오디오북 시리즈",
          path: "/audio/series",
          library_type: "audiobook",
          has_audio: true,
          created_at: "2026-03-21T00:00:00Z",
          updated_at: "2026-03-21T00:00:00Z",
        }}
      />,
    );

    expect(queryByTestId("series-card-audio-icon")).not.toBeNull();
  });

  it("일반 도서 볼륨은 has_audio=true 이면 음표 아이콘을 표시한다", () => {
    const { queryByTestId } = render(
      <SeriesCard
        type="volume"
        item={{
          id: "volume-audio-icon",
          series_id: "series-1",
          title: "배경음 볼륨",
          volume_number: 3,
          path: "/books/volume-3.zip",
          has_audio: true,
          library_type: "book",
          chapter_count: 6,
          created_at: "2026-03-21T00:00:00Z",
          updated_at: "2026-03-21T00:00:00Z",
          is_bookmarked: false,
        }}
      />,
    );

    expect(queryByTestId("series-card-audio-icon")).not.toBeNull();
  });

  it("일반 시리즈는 has_audio=true 여도 음표 아이콘을 표시하지 않는다", () => {
    const { queryByTestId } = render(
      <SeriesCard
        type="series"
        item={{
          id: "series-book-audio",
          library_id: "library-1",
          title: "배경음 포함 시리즈",
          path: "/books/series-audio",
          library_type: "book",
          has_audio: true,
          chapter_count: 12,
          created_at: "2026-03-21T00:00:00Z",
          updated_at: "2026-03-21T00:00:00Z",
        }}
      />,
    );

    expect(queryByTestId("series-card-audio-icon")).toBeNull();
  });

  it("시리즈 display_unit이 volume이면 볼륨 개수를 우선 표시한다", () => {
    render(
      <SeriesCard
        type="series"
        item={{
          id: "series-volume-unit",
          library_id: "library-1",
          title: "볼륨형 시리즈",
          display_unit: "volume",
          volume_count: 13,
          chapter_count: 13,
          path: "/books/series",
          created_at: "2026-03-21T00:00:00Z",
          updated_at: "2026-03-21T00:00:00Z",
        }}
      />,
    );

    expect(screen.getByText("series.unit.volume")).toBeInTheDocument();
    expect(screen.queryByText("series.unit.chapter_count")).toBeNull();
  });

  const chapterProgressSeries = {
    id: "series-chapter-progress",
    library_id: "library-1",
    title: "챕터 진행률 시리즈",
    display_unit: "chapter" as const,
    volume_count: 85,
    chapter_count: 85,
    // 페이지 기준으로는 3358 / 4892 = 68%
    total_page_count: 4892,
    read_page_count: 3358,
    // 69개 완독 + 읽는 중인 챕터 97.6%
    read_chapter_units: 69.976,
    path: "/books/series",
    created_at: "2026-03-21T00:00:00Z",
    updated_at: "2026-03-21T00:00:00Z",
  };

  it("시리즈 카드는 페이지 수가 아니라 챕터 수 기준으로 진행률을 표시한다", () => {
    render(<SeriesCard type="series" item={chapterProgressSeries} progressStyle="overlay" />);

    expect(screen.getByText("82%")).toBeInTheDocument();
    expect(screen.queryByText("68%")).toBeNull();
  });

  it("오디오북 시리즈 카드는 재생 시간 기준 진행률을 유지한다", () => {
    render(
      <SeriesCard type="series" item={{ ...chapterProgressSeries, library_type: "audiobook" }} progressStyle="overlay" />,
    );

    expect(screen.getByText("68%")).toBeInTheDocument();
  });
});

describe("SeriesCard navigateTo", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("navigateTo가 있으면 카드 클릭 시 기본 볼륨 경로 대신 지정 경로로 이동한다", () => {
    render(
      <SeriesCard
        type="volume"
        item={{
          id: "volume-3",
          series_id: "series-3",
          title: "볼륨 3",
          volume_number: 3,
          path: "/books/volume-3.zip",
          library_type: "book",
          chapter_count: 5,
          created_at: "2026-03-21T00:00:00Z",
          is_bookmarked: false,
        }}
        navigateTo="/series/series-3"
      />,
    );

    const card = screen.getByText("볼륨 3").closest('[role="button"]');
    fireEvent.click(card!);

    expect(mocks.navigateMock).toHaveBeenCalledWith("/series/series-3");
  });
});

describe("SeriesCard Bookmark / Like behavior", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("volume 타입 카드에 is_bookmarked가 제공되면 좋아요 토글 메뉴가 노출된다", async () => {
    render(
      <SeriesCard
        type="volume"
        item={{
          id: "volume-like",
          series_id: "series-parent",
          title: "좋아요 볼륨",
          volume_number: 1,
          path: "/books/volume-like.zip",
          library_type: "book",
          chapter_count: 5,
          created_at: "2026-03-21T00:00:00Z",
          is_bookmarked: false,
        }}
      />,
    );

    // 메뉴 열기
    fireEvent.click(screen.getByTitle("series.card.menu_tooltip"));

    // 좋아요(like) 버튼이 노출되는지 확인
    const likeButton = screen.getByText("series.action.like");
    expect(likeButton).toBeInTheDocument();

    // 클릭 시 seriesAPI.update 가 series_id와 함께 호출되는지 확인
    fireEvent.click(likeButton);
    expect(mocks.seriesUpdateMock).toHaveBeenCalledWith("series-parent", {
      is_bookmarked: true,
    });
  });

  it("volume 타입 카드가 이미 좋아요 상태(is_bookmarked=true)이면 해제 메뉴가 노출되고 클릭 시 해제 API를 호출한다", async () => {
    render(
      <SeriesCard
        type="volume"
        item={{
          id: "volume-like",
          series_id: "series-parent",
          title: "좋아요 볼륨",
          volume_number: 1,
          path: "/books/volume-like.zip",
          library_type: "book",
          chapter_count: 5,
          created_at: "2026-03-21T00:00:00Z",
          is_bookmarked: true,
        }}
      />,
    );

    // 메뉴 열기
    fireEvent.click(screen.getByTitle("series.card.menu_tooltip"));

    // 좋아요 취소(unlike) 버튼이 노출되는지 확인
    const unlikeButton = screen.getByText("series.action.unlike");
    expect(unlikeButton).toBeInTheDocument();

    // 클릭 시 seriesAPI.update 가 series_id와 함께 호출되는지 확인
    fireEvent.click(unlikeButton);
    expect(mocks.seriesUpdateMock).toHaveBeenCalledWith("series-parent", {
      is_bookmarked: false,
    });
  });
});
