import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getAuthenticatedImageUrl } from "./image";

const { origin, host, port } = window.location;

describe("getAuthenticatedImageUrl", () => {
  beforeEach(() => {
    localStorage.setItem("access_token", "test-token");
  });

  afterEach(() => {
    localStorage.clear();
    vi.unstubAllEnvs();
  });

  it.each([
    ["/api/v1/series/1/thumbnail", "/api/v1/series/1/thumbnail?token=test-token"],
    ["/api/v1/series/1/characters/2/image?t=1", "/api/v1/series/1/characters/2/image?t=1&token=test-token"],
    ["images/cover.png", "images/cover.png?token=test-token"],
    [`${origin}/api/v1/volumes/1/thumbnail?t=1`, `${origin}/api/v1/volumes/1/thumbnail?t=1&token=test-token`],
    [`//${host}/api/v1/volumes/1/thumbnail`, `//${host}/api/v1/volumes/1/thumbnail?token=test-token`],
  ])("앱 자신의 주소에는 토큰을 붙인다: %s", (url, expected) => {
    expect(getAuthenticatedImageUrl(url)).toBe(expected);
  });

  it.each([
    "https://images.example.com/character.png",
    "http://images.example.com/character.png?size=large",
    "HTTPS://images.example.com/character.png",
    "//images.example.com/character.png",
    // 브라우저는 역슬래시를 슬래시로 읽고, 앞의 공백과 중간의 줄바꿈을 버린다.
    "/\\images.example.com/character.png",
    " https://images.example.com/character.png",
    "/\n/images.example.com/character.png",
    // 앱 주소로 시작하지만 images.example.com으로 가는 주소
    `${origin}@images.example.com/character.png`,
    // 끝의 공백은 버려지지만, 뒤에 토큰을 붙이면 호스트에 남는다.
    `${origin} `,
    // 호스트가 같아도 포트나 프로토콜이 다르면 다른 출처다.
    `http://${window.location.hostname}:${Number(port) + 1}/character.png`,
    `https://${host}/character.png`,
    "data:image/png;base64,iVBORw0KGgo=",
    // blob: 주소의 origin은 현재 페이지와 같다.
    `blob:${origin}/0b1f0c5e-3f0e-4a53-9d0e-1f6a0f3f7c11`,
    "https://",
  ])("그 밖의 주소는 그대로 돌려준다: %j", (url) => {
    expect(getAuthenticatedImageUrl(url)).toBe(url);
  });

  it("VITE_API_URL로 지정한 API의 주소에도 토큰을 붙인다", async () => {
    vi.stubEnv("VITE_API_URL", "https://api.example.com/api/v1");
    vi.resetModules();
    const { getAuthenticatedImageUrl } = await import("./image");

    expect(getAuthenticatedImageUrl("https://api.example.com/api/v1/series/1/thumbnail")).toBe(
      "https://api.example.com/api/v1/series/1/thumbnail?token=test-token",
    );
    expect(getAuthenticatedImageUrl("/api/v1/series/1/thumbnail")).toBe(
      "/api/v1/series/1/thumbnail?token=test-token",
    );
    expect(getAuthenticatedImageUrl("https://images.example.com/character.png")).toBe(
      "https://images.example.com/character.png",
    );
    expect(getAuthenticatedImageUrl("https://api.example.com.example.net/character.png")).toBe(
      "https://api.example.com.example.net/character.png",
    );
  });

  it("토큰이 없으면 주소를 그대로 돌려준다", () => {
    localStorage.removeItem("access_token");

    expect(getAuthenticatedImageUrl("/api/v1/series/1/thumbnail")).toBe("/api/v1/series/1/thumbnail");
  });
});
