import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useNavigate } from "react-router-dom";
import { SettingsPage } from "./Settings";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key }),
}));

vi.mock("../stores/authStore", () => ({
  useAuthStore: (selector: (s: { user: { role: string } }) => unknown) =>
    selector({ user: { role: "MASTER" } }),
}));

vi.mock("../api/client", () => ({
  systemAPI: { getVersion: vi.fn().mockResolvedValue({ needs_update: false }) },
  pluginAPI: { getUpdates: vi.fn().mockResolvedValue({ has_updates: false }) },
}));

vi.mock("../components/headers/Header", () => ({ Header: () => <div data-testid="header" /> }));
vi.mock("../components/Sidebar", () => ({ Sidebar: () => <div data-testid="sidebar" /> }));
vi.mock("../components/headers/SubHeader", () => ({
  SubHeader: () => {
    const navigate = useNavigate();
    return (
      <button type="button" onClick={() => navigate(-1)}>
        back-btn
      </button>
    );
  },
}));
vi.mock("../components/settings/GeneralTab", () => ({ GeneralTab: () => <div>general-tab</div> }));
vi.mock("../components/settings/StatisticsTab", () => ({ StatisticsTab: () => <div>stats-tab</div> }));
vi.mock("../components/settings/MetadataTab", () => ({ MetadataTab: () => <div>metadata-tab</div> }));
vi.mock("../components/settings/ViewerTab", () => ({ ViewerTab: () => <div>viewer-tab</div> }));
vi.mock("../components/settings/LibrariesTab", () => ({ LibrariesTab: () => <div>libraries-tab</div> }));
vi.mock("../components/settings/UsersTab", () => ({ UsersTab: () => <div>users-tab</div> }));
vi.mock("../components/settings/SystemTab", () => ({ SystemTab: () => <div>system-tab</div> }));
vi.mock("../components/settings/AccountTab", () => ({ AccountTab: () => <div>account-tab</div> }));
vi.mock("../components/settings/PluginsTab", () => ({ PluginsTab: () => <div>plugins-tab</div> }));

describe("SettingsPage tab navigation history", () => {
  it("replaces history on tab switch so Back returns directly to the previous route", () => {
    render(
      <MemoryRouter initialEntries={["/", "/settings?tab=general"]} initialIndex={1}>
        <Routes>
          <Route path="/" element={<div data-testid="home-page">home</div>} />
          <Route path="/settings" element={<SettingsPage />} />
        </Routes>
      </MemoryRouter>,
    );

    expect(screen.getByText("general-tab")).toBeTruthy();

    fireEvent.click(screen.getByText("settings.tabs.libraries"));
    expect(screen.getByText("libraries-tab")).toBeTruthy();

    fireEvent.click(screen.getByText("settings.tabs.account"));
    expect(screen.getByText("account-tab")).toBeTruthy();

    // Clicking Back should skip internal tab switches and return directly to Home
    fireEvent.click(screen.getByText("back-btn"));
    expect(screen.getByTestId("home-page")).toBeTruthy();
  });
});
