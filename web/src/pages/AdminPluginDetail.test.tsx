import { render, screen } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { describe, expect, it, vi } from "vitest";

import type { PluginInstallation } from "@/api/types";

import AdminPluginDetail from "./AdminPluginDetail";

function query<T>(data: T) {
  return {
    data,
    isLoading: false,
    isSuccess: true,
    isError: false,
    isFetching: false,
    refetch: vi.fn(),
  };
}

vi.mock("@/hooks/queries/admin/plugins", () => ({
  useAdminPluginInstallations: () => query([INSTALLATION]),
  useAdminPluginCatalog: () => query([]),
  useAdminPluginProvisioningStatus: () => query([]),
  useUpdatePluginInstallation: () => ({ mutate: vi.fn(), isPending: false }),
  useApplyPluginUpdate: () => ({ mutate: vi.fn(), isPending: false }),
  useRestartPluginInstallation: () => ({ mutate: vi.fn(), isPending: false }),
  useDeletePluginInstallation: () => ({ mutate: vi.fn(), isPending: false }),
  useInstallPlugin: () => ({ mutate: vi.fn(), isPending: false }),
  useSavePluginConfig: () => ({ mutate: vi.fn(), isPending: false }),
  useTestPluginConfig: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useSavePluginAuthBinding: () => ({ mutate: vi.fn(), isPending: false }),
  useSavePluginTaskBinding: () => ({ mutate: vi.fn(), isPending: false }),
}));

const PRESENTATION = {
  display_name: "MDBList Ratings",
  summary: "Aggregated star ratings and age ratings from MDBList.",
  description_markdown: "Fills in ratings other providers leave empty.",
  setup_markdown: "Create a **free API key**, then add it below. <script>alert(1)</script>",
  homepage_url: "",
  source_url: "https://github.com/Silo-Server/silo-plugin-metadata-mdblist",
  support_url: "",
  changelog_url: "https://github.com/Silo-Server/silo-plugin-metadata-mdblist/releases",
  publisher_name: "Silo",
  publisher_url: "",
  license_spdx: "AGPL-3.0-only",
};

const INSTALLATION: PluginInstallation = {
  id: 7,
  repository_id: 1,
  plugin_id: "silo.mdblist",
  version: "0.1.0",
  install_path: "/plugins/mdblist",
  enabled: true,
  runtime: { resident: false, state: "stopped", restart_count: 0 },
  source_kind: "silo",
  repository_name: "Silo plugins",
  updates_paused: false,
  connection_check_supported: true,
  presentation: PRESENTATION,
  capabilities: [{ type: "metadata_provider.v1", id: "mdblist", display_name: "MDBList" }],
  global_config_schema: [
    {
      key: "account",
      title: "MDBList Account",
      description: "MDBList API key.",
      json_schema: "{}",
      required: true,
    },
  ],
  user_config_schema: [],
  routes: [],
  assets: [],
  global_configs: [],
  auth_bindings: [],
  task_bindings: [],
  update_policy: "auto",
  signature: { state: "unknown" },
  created_at: "2026-09-14T10:00:00Z",
};

function renderPage() {
  return render(
    <MemoryRouter initialEntries={["/admin/plugins/silo.mdblist"]}>
      <Routes>
        <Route path="/admin/plugins/:pluginId" element={<AdminPluginDetail />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe("AdminPluginDetail", () => {
  it("renders setup Markdown as text, never as HTML", () => {
    const { container } = renderPage();
    expect(screen.getByText("free API key").tagName).toBe("STRONG");
    expect(container.querySelector("script")).toBeNull();
    expect(screen.getByText(/<script>alert\(1\)<\/script>/)).toBeInTheDocument();
  });
});

type QueryState<T> = {
  data?: T;
  isLoading: boolean;
  isSuccess: boolean;
  isError: boolean;
  isFetching: boolean;
  refetch: () => void;
};

let installationsQuery: QueryState<PluginInstallation[]> = query<PluginInstallation[]>([]);

let catalogQuery: QueryState<PluginCatalogEntry[]> = query<PluginCatalogEntry[]>([]);

const provisioningQuery: QueryState<PluginProvisionStatus[]> = query<PluginProvisionStatus[]>([]);

const catalogOptions: Array<{ enabled?: boolean }> = [];

const updateInstallationMock = vi.fn();

let updateInstallationPending = false;

const applyUpdateMock = vi.fn();

const restartMock = vi.fn();

let restartPending = false;

const deleteMock = vi.fn();

const installMock = vi.fn();

const saveConfigMock = vi.fn();

const saveAuthBindingMock = vi.fn();

const saveTaskBindingMock = vi.fn();

const navigateToPluginRouteMock = vi.fn();

const capturedConfigForms: Array<Record<string, unknown>> = [];

const capturedSelects: Array<Record<string, unknown>> = [];

const capturedSwitches: Array<Record<string, unknown>> = [];

function makeInstallation(overrides: Partial<PluginInstallation> = {}): PluginInstallation {
  return {
    id: 7,
    repository_id: 1,
    plugin_id: "silo.mdblist",
    version: "0.1.0",
    install_path: "/plugins/mdblist",
    signature: { state: "unsigned" },
    connection_check_supported: false,
    enabled: true,
    runtime: { resident: false, state: "stopped", restart_count: 0 },
    source_kind: "silo",
    repository_name: "Silo plugins",
    updates_paused: false,
    presentation: PRESENTATION,
    capabilities: [{ type: "metadata_provider.v1", id: "mdblist", display_name: "MDBList" }],
    global_config_schema: [
      {
        key: "account",
        title: "MDBList Account",
        description: "MDBList API key.",
        json_schema: "{}",
        required: true,
      },
    ],
    user_config_schema: [],
    routes: [],
    assets: [],
    global_configs: [],
    auth_bindings: [],
    task_bindings: [],
    update_policy: "auto",
    created_at: "2026-09-14T10:00:00Z",
    ...overrides,
  };
}

function makeCatalogEntry(overrides: Partial<PluginCatalogEntry> = {}): PluginCatalogEntry {
  return {
    repository_id: 1,
    plugin_id: "silo.manga-metadata",
    version: "0.1.1",
    archive_url: "https://example.com/manga",
    source_kind: "silo",
    repository_name: "Silo plugins",
    presentation: { ...PRESENTATION, display_name: "Manga Metadata", setup_markdown: "" },
    capabilities: [{ type: "metadata_provider.v1", id: "manga", display_name: "Manga" }],
    global_config_schema: [
      {
        key: "dump_path",
        title: "Dump storage path",
        description: "Where the dump is stored.",
        json_schema: "{}",
        required: false,
      },
    ],
    user_config_schema: [],
    routes: [],
    assets: [],
    ...overrides,
  };
}

function LocationProbe() {
  const location = useLocation();
  return <p data-testid="location">{`${location.pathname}${location.search}`}</p>;
}
