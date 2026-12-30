import axios, { AxiosError } from "axios";
import type { AxiosAdapter, AxiosResponse, InternalAxiosRequestConfig } from "axios";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const originalAdapter = axios.defaults.adapter;
const redirect = { pathname: "/", href: "" };

// refresh 토큰을 바꾼 뒤 2분 동안은 또 바꾸지 않고, 바로 이전 토큰에도 같은 답을 주는 서버. 쿠키와 localStorage는 모든 탭이 함께 쓴다.
let server: {
  accessToken: string;
  refreshToken: string;
  replacedToken: string; // refreshToken으로 바뀌기 전 토큰
  replacedAt: number;
  cookie: string;
  refreshRequests: number;
  failure: number | "network" | "unanswered" | "answer lost" | null; // 갱신 요청이 받는 오류
  refreshResponseDelays: number[]; // 갱신 응답이 브라우저에 도착할 때까지 걸리는 시간(요청 순서대로, 없으면 20)
};

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

const answer = (config: InternalAxiosRequestConfig, status: number, data: unknown = {}): AxiosResponse => {
  const response = { data, status, statusText: "", headers: {}, config };
  if (status >= 400) throw new AxiosError(`status ${status}`, undefined, config, null, response);
  return response;
};

const respond: AxiosAdapter = async (config) => {
  await wait(20);
  if (!config.url?.endsWith("/auth/refresh")) {
    const accepted = config.headers.Authorization === `Bearer ${server.accessToken}`;
    await wait(20);
    return answer(config, accepted ? 200 : 401, "books");
  }

  server.refreshRequests += 1;
  const token = JSON.parse(config.data).refresh_token ?? server.cookie;
  if (!token) return answer(config, 400);
  const justReplaced = Date.now() - server.replacedAt <= 120_000;
  if (token !== server.refreshToken && !(justReplaced && token === server.replacedToken)) return answer(config, 401);
  if (server.failure === "network") throw new AxiosError("Network Error", AxiosError.ERR_NETWORK, config);
  if (server.failure === "unanswered") return new Promise(() => {});
  if (typeof server.failure === "number") return answer(config, server.failure);
  if (!justReplaced) {
    server.replacedToken = token;
    server.replacedAt = Date.now();
    server.accessToken = `access-${server.refreshRequests}`;
    server.refreshToken = `refresh-${server.refreshRequests}`;
  }
  if (server.failure === "answer lost") return new Promise(() => {});
  const tokens = { access_token: server.accessToken, refresh_token: server.refreshToken };
  await wait(server.refreshResponseDelays.shift() ?? 20);
  server.cookie = tokens.refresh_token;
  return answer(config, 200, tokens);
};

const timeLimit = async ({ timeout }: InternalAxiosRequestConfig) => {
  await (timeout ? wait(timeout) : new Promise(() => {}));
  throw new AxiosError("timeout", AxiosError.ECONNABORTED);
};

const adapter: AxiosAdapter = (config) => Promise.race([respond(config), timeLimit(config)]);

// 탭마다 client 모듈이 따로 있다.
const openTab = async () => {
  vi.resetModules();
  return import("./client");
};

const finish = async (requests: Promise<unknown>[]) => {
  const results = Promise.allSettled(requests);
  await vi.runAllTimersAsync();
  return (await results).map((result) => (result.status === "fulfilled" ? "ok" : (result.reason.response?.status ?? "network")));
};

const storedTokens = () => [localStorage.getItem("access_token"), localStorage.getItem("refresh_token")];

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("location", redirect);
  redirect.href = "";
  axios.defaults.adapter = adapter;
  server = {
    accessToken: "access-0",
    refreshToken: "refresh-0",
    replacedToken: "",
    replacedAt: 0,
    cookie: "refresh-0",
    refreshRequests: 0,
    failure: null,
    refreshResponseDelays: [],
  };
  localStorage.setItem("access_token", "expired");
  localStorage.setItem("refresh_token", "refresh-0");
});

afterEach(() => {
  axios.defaults.adapter = originalAdapter;
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

it("renews once for requests that get 401 before and during the renewal", async () => {
  const { api, refreshAccessTokenForNonAxiosFlow } = await openTab();
  server.refreshResponseDelays = [100]; // 갱신이 끝나기 전에 모든 요청이 401을 받는다
  const requests = [api.get("/a"), api.get("/b"), refreshAccessTokenForNonAxiosFlow("expired"), wait(30).then(() => api.get("/c"))];
  expect(await finish(requests)).toEqual(["ok", "ok", "ok", "ok"]);
  expect(server.refreshRequests).toBe(1);
  expect(redirect.href).toBe("");
});

it.each(["", "refused"])("renews with the stored refresh token when the cookie is '%s'", async (cookie) => {
  const { api } = await openTab();
  server.cookie = cookie;
  expect(await finish([api.get("/a")])).toEqual(["ok"]);
});

it("uses the token another tab saved during the request instead of renewing", async () => {
  const { api } = await openTab();
  const otherTab = wait(10).then(() => localStorage.setItem("access_token", "access-0"));
  expect(await finish([api.get("/a"), otherTab])).toEqual(["ok", "ok"]);
  expect(server.refreshRequests).toBe(0);
});

it("still renews when the token another tab saved has expired as well", async () => {
  const { api } = await openTab();
  const otherTab = wait(10).then(() => localStorage.setItem("access_token", "also expired"));
  expect(await finish([api.get("/a"), otherTab])).toEqual(["ok", "ok"]);
  expect(server.refreshRequests).toBe(1);
});

it("gives up after two retries even if other tabs keep saving tokens", async () => {
  const { api } = await openTab();
  const sent: unknown[] = [];
  const refuseAll: AxiosAdapter = async (config) => {
    sent.push(config.headers.Authorization);
    await wait(20);
    localStorage.setItem("access_token", `other tab ${sent.length}`);
    return answer(config, 401);
  };
  expect(await finish([api.get("/a", { adapter: refuseAll })])).toEqual([401]);
  expect(sent).toEqual(["Bearer expired", "Bearer other tab 1", "Bearer other tab 2"]);
});

it("keeps every tab signed in when they renew with the same token and the first answer comes last", async () => {
  server.refreshResponseDelays = [30_000, 500, 20];
  const tabs = [await openTab(), await openTab(), await openTab()];
  expect(await finish(tabs.map(({ api }) => api.get("/a")))).toEqual(["ok", "ok", "ok"]);
  expect(server.refreshRequests).toBe(3);
  expect(storedTokens()).toEqual(["access-1", "refresh-1"]);
  expect(redirect.href).toBe("");
});

it("waits for a server that takes 30 seconds to renew", async () => {
  const { api } = await openTab();
  server.refreshResponseDelays = [30_000];
  expect(await finish([api.get("/a")])).toEqual(["ok"]);
});

// 다른 탭에서 새로 로그인했는데 이 탭의 갱신이 거부되거나 실패하는 경우
it.each([401, "network"] as const)("uses the token another tab saved while its own renewal failed with %s", async (failure) => {
  const { api } = await openTab();
  server.failure = failure;
  const otherTab = wait(50).then(() => {
    localStorage.setItem("access_token", "access-0");
    localStorage.setItem("refresh_token", "refresh-0");
  });
  expect(await finish([api.get("/a"), otherTab])).toEqual(["ok", "ok"]);
  expect(storedTokens()).toEqual(["access-0", "refresh-0"]);
  expect(redirect.href).toBe("");
});

it.each(["network", "unanswered", "answer lost", 500, 503] as const)("stays signed in when renewing fails with %s", async (failure) => {
  const { api } = await openTab();
  server.failure = failure;
  expect(await finish([api.get("/a")])).toEqual([typeof failure === "number" ? failure : "network"]);
  expect(server.refreshRequests).toBe(1);
  expect(storedTokens()).toEqual(["expired", "refresh-0"]);
  expect(redirect.href).toBe("");

  server.failure = null;
  expect(await finish([api.get("/a")])).toEqual(["ok"]);
});

it("stops waiting for an unanswered renewal with the stored refresh token as well", async () => {
  const { api } = await openTab();
  server.cookie = "refused";
  server.failure = "unanswered";
  expect(await finish([api.get("/a")])).toEqual(["network"]);
  expect(redirect.href).toBe("");
});

it("signs out when the server refuses the refresh token", async () => {
  const { api } = await openTab();
  server.failure = 401;
  expect(await finish([api.get("/a")])).toEqual([401]);
  expect(storedTokens()).toEqual([null, null]);
  expect(redirect.href).toBe("/login");
});

it("stops waiting for an unanswered viewer start", async () => {
  const { api, viewerAPI } = await openTab();
  localStorage.setItem("access_token", "access-0");
  api.defaults.adapter = (config) => timeLimit(config);
  expect(await finish([viewerAPI.start({ series_id: "s", chapter_id: "c" })])).toEqual(["network"]);
});
