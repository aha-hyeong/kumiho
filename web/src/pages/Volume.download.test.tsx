import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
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
  volumeAPI: { getChapters: () => Promise.resolve({ data: { chapters: [] } }) },
}));

vi.mock("../utils/download", () => ({ initiateDownload: vi.fn() }));
vi.mock("../stores/authStore", () => ({ useAuthStore: () => ({ role: "MASTER" }) }));
vi.mock("../components/headers/Header", () => ({ Header: () => null }));
vi.mock("../components/headers/SubHeader", () => ({ SubHeader: () => null }));
vi.mock("../components/Sidebar", () => ({ Sidebar: () => null }));

describe("VolumePage download", () => {
  // 버튼이 핸들러에 무엇을 넘기는지까지 확인하려고 SeriesInfoCard와 AlertModal은 실제 컴포넌트를 쓴다.
  it("정보 카드의 다운로드 버튼은 현재 볼륨의 주소를 요청한다", async () => {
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

    fireEvent.click(await screen.findByRole("button", { name: "series.action.download" }));
    fireEvent.click(screen.getByRole("button", { name: "common.confirm" }));

    expect(initiateDownload).toHaveBeenCalledExactlyOnceWith("/api/v1/download/volumes/volume-1");
  });
});
