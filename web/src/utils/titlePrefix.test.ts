import { describe, expect, it } from "vitest";
import { stripDuplicateSeriesPrefix } from "./titlePrefix";

describe("stripDuplicateSeriesPrefix", () => {
  it("strips duplicated series title prefix with space separator", () => {
    expect(
      stripDuplicateSeriesPrefix("1인 방송의 전설이 되다", "1인 방송의 전설이 되다 001-025"),
    ).toBe("001-025");
  });

  it("strips duplicated prefix with hyphen/underscore/bracket separators", () => {
    expect(stripDuplicateSeriesPrefix("나 혼자만 레벨업", "나 혼자만 레벨업 - 01권")).toBe("01권");
    expect(stripDuplicateSeriesPrefix("One Piece", "one piece_v01")).toBe("v01");
    expect(stripDuplicateSeriesPrefix("작품명", "작품명[01권]")).toBe("[01권]");
  });

  it("handles Unicode NFD vs NFC normalization", () => {
    const nfdTitle = "아르카디아".normalize("NFD");
    expect(stripDuplicateSeriesPrefix(nfdTitle, "아르카디아 01권")).toBe("01권");
  });

  it("falls back to folder basename from seriesPath when seriesTitle differs", () => {
    expect(
      stripDuplicateSeriesPrefix(
        "The Legend of Solo Stream",
        "1인 방송의 전설이 되다 026-050",
        "/books/ebook/1인 방송의 전설이 되다",
      ),
    ).toBe("026-050");
  });

  it("keeps original title when no boundary separator or when result would be empty", () => {
    expect(stripDuplicateSeriesPrefix("작품", "작품명 01권")).toBe("작품명 01권");
    expect(stripDuplicateSeriesPrefix("단권 작품", "단권 작품")).toBe("단권 작품");
    expect(stripDuplicateSeriesPrefix("단권 작품", "단권 작품 - ")).toBe("단권 작품 - ");
  });
});
