import { beforeEach, expect, it, vi } from "vitest";
import type { User } from "../types/user";
import { useAuthStore } from "./authStore";

const me = vi.hoisted(() => vi.fn());
vi.mock("../api/client", () => ({ authAPI: { me } }));
vi.mock("../hooks/useSSE", () => ({ disconnectSSE: vi.fn() }));

const user = { id: "user1", username: "reader" } as User;

beforeEach(() => {
  localStorage.setItem("access_token", "test-only");
  localStorage.setItem("refresh_token", "test-only");
  useAuthStore.setState({ user, isAuthenticated: true, isLoading: true });
});

it.each([
  ["a network error", new Error("Network Error")],
  ["a server error", { response: { status: 503 } }],
])("stays signed in when the check fails with %s", async (_, error) => {
  me.mockRejectedValue(error);
  await useAuthStore.getState().checkAuth();
  expect(useAuthStore.getState()).toMatchObject({ user, isAuthenticated: true, isLoading: false });
  expect(localStorage.getItem("access_token")).toBe("test-only");
  expect(localStorage.getItem("refresh_token")).toBe("test-only");
});

it("signs out when the server refuses the login", async () => {
  me.mockRejectedValue({ response: { status: 401 } });
  await useAuthStore.getState().checkAuth();
  expect(useAuthStore.getState()).toMatchObject({ user: null, isAuthenticated: false, isLoading: false });
  expect(localStorage.getItem("access_token")).toBeNull();
  expect(localStorage.getItem("refresh_token")).toBeNull();
});
