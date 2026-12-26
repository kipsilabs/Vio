import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";

import type { components } from "@/api/v2/schema";
import { installV2Recorder, v2Recorder } from "@/test/v2Recorder";

import {
  answerAdminCollections,
  storedAdminCollection as stored,
} from "./adminCollections.test-support";

import AdminCollections from "./AdminCollections";

vi.mock("@/api/v2/request", async () => (await import("@/test/v2Recorder")).mockV2Request());
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn(), warning: vi.fn() } }));
vi.mock("@/hooks/queries/admin/libraries", () => ({
  useAdminLibraries: () => ({
    data: [
      { id: 1, name: "Movies" },
      { id: 2, name: "Kids" },
      { id: 3, name: "TV Shows" },
    ],
  }),
}));
vi.mock("@/hooks/queries/admin/taskJobs", () => ({
  useAdminTaskJobs: () => ({ data: [] }),
}));
vi.mock("@/components/realtimeEventsContext", () => ({ useEventChannel: vi.fn() }));
vi.mock("@/components/collections/StarterPacksDialog", () => ({
  StarterPacksDialog: () => null,
}));

installV2Recorder();

type AdminCollection = components["schemas"]["AdminCollection"];

function stored(title: string, overrides: Partial<AdminCollection> = {}): AdminCollection {
  return {
    id: title.toLowerCase().replace(/\W+/g, "-"),
    library_id: "1",
    library_ids: ["1"],
    slug: "",
    title,
    description: "",
    collection_type: "manual",
    visibility: "visible",
    sort_order: 0,
    group_id: null,
    featured: false,
    poster_url: "",
    poster_is_collage: false,
    backdrop_url: "",
    source_url: "",
    query_definition: {},
    sort_config: {},
    source_config: {},
    management_mode: "manual",
    management_source: "",
    management_key: "",
    last_sync_status: "",
    last_sync_message: "",
    item_count: 0,
    home_row_count: 0,
    row_count: 0,
    created_at: "2026-01-02T03:04:05.000Z",
    updated_at: "2026-01-02T03:04:05.000Z",
    ...overrides,
  };
}

let items: AdminCollection[];

function renderPage() {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={["/admin/collections"]}>
        <Routes>
          <Route
            path="/admin/collections"
            element={
              <>
                <AdminCollections />
                <Where />
              </>
            }
          />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const location = () => screen.getByRole("status", { name: "Location" }).textContent;
const bar = () => screen.getByRole("group", { name: "Selected collections" });

async function enterSelectMode() {
  const user = userEvent.setup();
  await screen.findByText("Studio Ghibli");
  await user.click(screen.getByRole("button", { name: "More" }));
  await user.click(await screen.findByRole("menuitem", { name: "Select collections" }));
  return user;
}

async function pick(user: ReturnType<typeof userEvent.setup>, ...titles: string[]) {
  for (const title of titles)
    await user.click(screen.getByRole("checkbox", { name: `Select ${title}` }));
}

beforeEach(() => {
  vi.stubGlobal(
    "IntersectionObserver",
    class {
      readonly root = null;
      readonly rootMargin = "0px";
      readonly thresholds = [0];
      observe = () => undefined;
      unobserve = () => undefined;
      disconnect = () => undefined;
      takeRecords = () => [];
    },
  );
  items = [
    stored("Best Picture Winners", {
      collection_type: "mdblist",
      library_ids: ["1", "2"],
      item_count: 96,
      home_row_count: 1,
      row_count: 1,
    }),
    stored("Christmas Classics", { collection_type: "smart", item_count: 41 }),
    stored("Netflix Originals", {
      collection_type: "tmdb",
      library_ids: ["1", "3"],
      item_count: 182,
    }),
    stored("Staff Picks", { visibility: "hidden", row_count: 2, item_count: 14 }),
    stored("Studio Ghibli", { library_ids: ["1", "2"], item_count: 23 }),
    stored("Trending This Week", { collection_type: "tmdb", item_count: 20, row_count: 2 }),
  ];
  v2Recorder.answer("GET /api/v2/admin/collections", () => ({ items, groups: [] }));
  v2Recorder.answer("GET /api/v2/admin/collections/capabilities", {
    groups: true,
    imports: true,
    import_sources: [],
    artwork: true,
    item_reorder: true,
    section_references: true,
  });
  v2Recorder.answer("GET /api/v2/admin/collections/{id}", (call: RecordedCall) =>
    items.find((entry) => call.path.endsWith(`/${entry.id}`)),
  );
  v2Recorder.answer("DELETE /api/v2/admin/collections/{id}", undefined);
  v2Recorder.answer("POST /api/v2/admin/collections/{id}/sync", {
    status: "success",
    message: "",
    items_matched: 3,
  });
});

describe("AdminCollections More", () => {
  it("holds the page's rare actions, each with one line of help", async () => {
    const user = userEvent.setup();
    renderPage();
    await screen.findByText("Studio Ghibli");
    await user.click(screen.getByRole("button", { name: "More" }));
    const menu = await screen.findByRole("menu");
    const entries = within(menu).getAllByRole("menuitem");
    expect(entries.map((entry) => entry.getAttribute("aria-describedby") !== null)).toEqual([
      true,
      true,
      true,
    ]);
    // Templates are suggestions inside New collection's Synced list step.
    expect(entries.map((entry) => entry.textContent)).toEqual([
      "Starter packs…Add a ready-made set of collections to a library.",
      "Select collectionsSync, show, hide or delete several at once.",
      "Delete all in this view…Every collection the current filters show.",
    ]);
  });
});

describe("AdminCollections Select collections", () => {
  it("deletes only what rows currently don't use, and names the ones it keeps", async () => {
    renderPage();
    const user = await enterSelectMode();
    await pick(user, "Best Picture Winners", "Staff Picks");
    await user.click(within(bar()).getByRole("button", { name: "Hide from tabs" }));
    expect(
      await screen.findByRole("alertdialog", {
        name: "Hide Best Picture Winners from Collections tabs?",
      }),
    ).toHaveTextContent(
      "It leaves Movies › Collections and Kids › Collections. 1 row still shows it, but its See all won't open while it's hidden.",
    );
  });

  it("deletes only what rows don't use, and names the ones it keeps", async () => {
    renderPage();
    const user = await enterSelectMode();
    await pick(user, "Netflix Originals", "Trending This Week", "Studio Ghibli");
    await user.click(within(bar()).getByRole("button", { name: "Delete…" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Delete 2 collections?" });
    expect(dialog).toHaveTextContent(
      "They're removed for everyone. Their titles stay in your libraries.",
    );
    expect(dialog).toHaveTextContent("1 is kept because rows use it: Trending This Week.");
    expect(dialog).toHaveTextContent("This can't be undone.");
    await user.click(within(dialog).getByRole("button", { name: "Delete 2" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());

    const removes = v2Recorder.callsOf("DELETE /api/v2/admin/collections/{id}");
    expect(removes.map((call) => call.path).sort()).toEqual([
      "/api/v2/admin/collections/netflix-originals",
      "/api/v2/admin/collections/studio-ghibli",
    ]);
    for (const call of removes) expect(call.headers["If-Match"]).toBe(`"${call.path}#1"`);
  });
});
