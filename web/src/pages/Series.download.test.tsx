import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { initiateDownload } from "../utils/download";
import { SeriesPage } from "./Series";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key }),
  Trans: () => null,
}));

vi.mock("../api/client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/client")>()),
  api: {
    get: (url: string) => {
      const responses: Record<string, unknown> = {
        "/series/series-1": { id: "series-1", title: "시리즈", path: "/books" },
        "/series/series-1/volumes?parent_id=root": { volumes: [{ id: "volume-1", title: "1권", volume_number: 1, path: "/books/1.zip" }] },
        "/series/series-1/progress": { progress: null, summary: null },
      };
      if (!(url in responses)) throw new Error(`Unhandled api.get(${url})`);
      return Promise.resolve({ data: responses[url] });
    },
  },
  seriesAPI: { getCharacters: () => Promise.resolve({ characters: [] }) },
}));

vi.mock("../utils/download", () => ({ initiateDownload: vi.fn() }));
vi.mock("../stores/authStore", () => ({ useAuthStore: () => ({ role: "MASTER" }) }));
vi.mock("../components/headers/Header", () => ({ Header: () => null }));
vi.mock("../components/headers/SubHeader", () => ({ SubHeader: () => null }));
vi.mock("../components/Sidebar", () => ({ Sidebar: () => null }));
vi.mock("../components/SeriesInfoCard", () => ({
  SeriesInfoCard: ({ onDownload }: { onDownload: () => void }) => <button onClick={onDownload}>download series</button>,
}));
vi.mock("../components/SeriesCard", () => ({
  SeriesCard: ({ onDownload }: { onDownload: () => void }) => <button onClick={onDownload}>download volume</button>,
}));

describe.each([
  ["series", "/api/v1/download/series/series-1"],
  ["volume", "/api/v1/download/volumes/volume-1"],
])("SeriesPage %s download", (target, url) => {
  const message = `series.alert.download_${target}_confirm`;

  const download = async () => {
    render(
      <MemoryRouter initialEntries={["/series/series-1"]}>
        <Routes>
          <Route
            path="/series/:id"
            element={<SeriesPage />}
          />
        </Routes>
      </MemoryRouter>,
    );
    fireEvent.click(await screen.findByText(`download ${target}`));
    expect(screen.getByText(message)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "common.confirm" }));
  };

  beforeEach(() => {
    vi.mocked(initiateDownload).mockReset();
  });

  it("확인하면 주소를 요청하고 확인 창을 닫는다", async () => {
    await download();

    expect(initiateDownload).toHaveBeenCalledExactlyOnceWith(url);
    await waitFor(() => expect(screen.queryByText(message)).not.toBeInTheDocument());
  });

  it("다운로드를 시작하지 못하면 화면에서 알린다", async () => {
    vi.mocked(initiateDownload).mockRejectedValue(new Error("Network Error"));
    await download();

    expect(await screen.findByText("series.alert.download_failed")).toBeInTheDocument();
  });
});
