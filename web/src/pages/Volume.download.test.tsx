import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import type { ReactNode } from "react";
import { initiateDownload } from "../utils/download";
import { VolumePage } from "./Volume";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key, i18n: { language: "ko" } }),
  Trans: ({ children }: { children?: ReactNode }) => children,
}));

vi.mock("../api/client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/client")>()),
  api: {
    get: (url: string) => {
      const responses: Record<string, unknown> = {
        "/volumes/volume-1": { id: "volume-1", series_id: "series-1", title: "볼륨 1", volume_number: 1, path: "/books/1.zip" },
        "/series/series-1/volumes?parent_id=volume-1": { volumes: [] },
        "/series/series-1": { id: "series-1", title: "시리즈", path: "/books" },
        "/volumes/volume-1/progress": { progress_list: [] },
      };
      if (!(url in responses)) throw new Error(`Unhandled api.get(${url})`);
      return Promise.resolve({ data: responses[url] });
    },
  },
  volumeAPI: {
    getChapters: () =>
      Promise.resolve({ data: { chapters: [{ id: "chapter-1", volume_id: "volume-1", title: "1화", chapter_number: 1, page_count: 10 }] } }),
  },
}));

vi.mock("../utils/download", () => ({ initiateDownload: vi.fn() }));
vi.mock("../stores/authStore", () => ({ useAuthStore: () => ({ role: "MASTER" }) }));
vi.mock("../components/headers/Header", () => ({ Header: () => null }));
vi.mock("../components/headers/SubHeader", () => ({ SubHeader: () => null }));
vi.mock("../components/Sidebar", () => ({ Sidebar: () => null }));

function renderVolumePage() {
  render(
    <MemoryRouter initialEntries={["/volumes/volume-1"]}>
      <Routes>
        <Route
          path="/volumes/:volumeId"
          element={<VolumePage />}
        />
      </Routes>
    </MemoryRouter>,
  );
}

// 버튼이 핸들러에 무엇을 넘기는지까지 확인하려고 SeriesInfoCard와 AlertModal은 실제 컴포넌트를 쓴다.
async function downloadVolume() {
  fireEvent.click(await screen.findByRole("button", { name: "series.action.download" }));
  fireEvent.click(screen.getByRole("button", { name: "common.confirm" }));
}

async function downloadChapter() {
  fireEvent.click(await screen.findByRole("button", { name: "series.action.more" }));
  const menu = within(document.getElementById("chapter-dropdown-chapter-1")!);
  fireEvent.click(menu.getByText("series.action.download"));
}

describe("VolumePage download", () => {
  beforeEach(() => {
    vi.mocked(initiateDownload).mockReset();
  });

  it("정보 카드의 다운로드 버튼은 현재 볼륨의 주소를 요청하고 확인 창을 닫는다", async () => {
    renderVolumePage();
    await downloadVolume();

    expect(initiateDownload).toHaveBeenCalledExactlyOnceWith("/api/v1/download/volumes/volume-1");
    await waitFor(() => expect(screen.queryByText("series.alert.download_volume_confirm")).not.toBeInTheDocument());
  });

  it("챕터 메뉴의 다운로드 버튼은 그 챕터의 주소를 요청하고 메뉴를 닫는다", async () => {
    renderVolumePage();
    await downloadChapter();

    expect(initiateDownload).toHaveBeenCalledExactlyOnceWith("/api/v1/download/chapters/chapter-1");
    expect(document.getElementById("chapter-dropdown-chapter-1")).not.toBeInTheDocument();
  });

  it.each([
    ["볼륨", downloadVolume],
    ["챕터", downloadChapter],
  ])("%s 다운로드를 시작하지 못하면 화면에서 알린다", async (_, download) => {
    vi.mocked(initiateDownload).mockRejectedValue(new Error("Network Error"));
    renderVolumePage();
    await download();

    expect(await screen.findByText("series.alert.download_failed")).toBeInTheDocument();
  });
});
