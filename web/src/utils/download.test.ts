import axios, { AxiosError } from "axios";
import type { AxiosAdapter } from "axios";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api } from "../api/client";
import { initiateDownload } from "./download";

const originalAdapters = [axios.defaults.adapter, api.defaults.adapter];
const url = "/api/v1/download/volumes/volume-1";
let downloads: string[];
let openedUrls: string[];
let requests: string[];
let refresh: "ok" | "refused";
let isOffline: boolean;
let hasCookie: boolean;
let fileStatus: number;

// access 토큰은 "valid"와 "renewed"만 받아 주는 서버. 쿠키가 있으면 토큰을 보지 않는다
const adapter: AxiosAdapter = async (config) => {
  requests.push(`${config.method} ${config.baseURL ?? ""}${config.url}`);
  if (isOffline) throw new AxiosError("Network Error", AxiosError.ERR_NETWORK, config);

  const isRefresh = config.url!.endsWith("/auth/refresh");
  const isAccepted = isRefresh
    ? refresh === "ok"
    : hasCookie || ["Bearer valid", "Bearer renewed"].includes(String(config.headers.Authorization));
  const status = isAccepted ? (isRefresh ? 200 : fileStatus) : 401;
  const response = {
    data: isRefresh ? { access_token: "renewed" } : {},
    status,
    statusText: "",
    headers: {},
    config,
  };
  if (status !== 200) throw new AxiosError("Refused", undefined, config, null, response);
  return response;
};

beforeEach(() => {
  downloads = [];
  openedUrls = [];
  requests = [];
  refresh = "ok";
  isOffline = false;
  hasCookie = false;
  fileStatus = 200;
  axios.defaults.adapter = adapter;
  api.defaults.adapter = adapter;
  vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
    if (this.hasAttribute("download")) downloads.push(this.getAttribute("href")!);
  });
  vi.stubGlobal("location", {
    pathname: "/volumes/volume-1",
    set href(value: string) {
      openedUrls.push(value);
    },
  });
});

afterEach(() => {
  [axios.defaults.adapter, api.defaults.adapter] = originalAdapters;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  localStorage.clear();
});

it("토큰이 유효하면 갱신하지 않고 내려받는다", async () => {
  localStorage.setItem("access_token", "valid");

  await initiateDownload(url);

  expect(downloads).toEqual([`${url}?token=valid`]);
  expect(requests).toEqual([`head ${url}`]);
  expect(openedUrls).toEqual([]);
});

it("토큰이 만료됐으면 갱신한 토큰으로 다시 확인하고 내려받는다", async () => {
  localStorage.setItem("access_token", "expired");

  await initiateDownload(url);

  expect(requests).toEqual([`head ${url}`, "post /api/v1/auth/refresh", `head ${url}`]);
  expect(downloads).toEqual([`${url}?token=renewed`]);
});

it("저장된 토큰 없이 쿠키로 로그인돼 있으면 토큰 없는 주소로 내려받는다", async () => {
  hasCookie = true;

  await initiateDownload(url);

  expect(downloads).toEqual([url]);
});

it("로그인이 끝났으면 내려받지 않고 로그인 화면을 연다", async () => {
  localStorage.setItem("access_token", "expired");
  refresh = "refused";

  await expect(initiateDownload(url)).rejects.toThrow();

  expect(downloads).toEqual([]);
  expect(openedUrls).toEqual(["/login"]);
});

it.each(["valid", "expired"])("서버가 파일을 거절하면 내려받지 않고 화면도 옮기지 않는다 (토큰: %s)", async (token) => {
  localStorage.setItem("access_token", token);
  fileStatus = 404;

  await expect(initiateDownload(url)).rejects.toThrow();

  expect(downloads).toEqual([]);
  expect(openedUrls).toEqual([]);
});

it("서버에 연결할 수 없으면 내려받지 않고 화면도 옮기지 않는다", async () => {
  localStorage.setItem("access_token", "valid");
  isOffline = true;

  await expect(initiateDownload(url)).rejects.toThrow();

  expect(downloads).toEqual([]);
  expect(openedUrls).toEqual([]);
});
