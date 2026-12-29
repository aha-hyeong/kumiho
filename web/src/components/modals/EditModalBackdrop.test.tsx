import { describe, expect, it, vi } from "vitest";
import { fireEvent, render } from "@testing-library/react";
import { EditVolumeModal } from "./EditVolumeModal";
import type { Series, Volume } from "../../types/series";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key, i18n: { language: "ko" } }),
}));

vi.mock("../../api/client", () => ({
  volumeAPI: { update: vi.fn(), deleteThumbnail: vi.fn(), uploadThumbnail: vi.fn() },
  seriesAPI: { update: vi.fn() },
}));

describe("Edit modal backdrop click propagation", () => {
  it("stops backdrop click from bubbling to parent SeriesCard in EditVolumeModal", () => {
    const parentClick = vi.fn();
    const onClose = vi.fn();

    const volume = {
      id: "vol-1",
      series_id: "series-1",
      title: "Vol 1",
      volume_number: 1,
      path: "/books/test/vol1.zip",
    } as Volume;

    const series = {
      id: "series-1",
      title: "Test Series",
      path: "/books/test",
    } as Series;

    render(
      <div onClick={parentClick}>
        <EditVolumeModal
          isOpen
          onClose={onClose}
          volume={volume}
          series={series}
          onUpdate={vi.fn()}
        />
      </div>,
    );

    const overlay = document.body.querySelector('[class*="modalOverlay"]');
    expect(overlay).not.toBeNull();
    fireEvent.click(overlay!);

    expect(onClose).toHaveBeenCalledTimes(1);
    expect(parentClick).not.toHaveBeenCalled();
  });
});
