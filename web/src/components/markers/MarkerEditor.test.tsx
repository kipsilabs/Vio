import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { installV2Recorder, v2Recorder } from "@/test/v2Recorder";
import { MarkerEditor } from "./MarkerEditor";

vi.mock("@/api/v2/request", async () => (await import("@/test/v2Recorder")).mockV2Request());
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
vi.mock("@/hooks/useIsActingAdmin", () => ({ useIsActingAdmin: () => true }));

installV2Recorder();

beforeEach(() => {
  v2Recorder.reset();
});

const empty = { source: null };
function fileMarkers(fileId: string, introStart: number | null) {
  return {
    file_id: fileId,
    intro:
      introStart == null
        ? empty
        : { start_seconds: introStart, end_seconds: introStart + 20, source: "manual" },
    recap: empty,
    credits: empty,
    preview: empty,
    marker_segments: [],
  };
}

describe("MarkerEditor", () => {
  it("saves to the file it loaded when the item primary file changes", async () => {
    const fileId = "9007199254740993";
    v2Recorder.answer("GET /api/v2/markers/items/{item_id}", fileMarkers(fileId, 10));
    v2Recorder.answer("PUT /api/v2/markers/items/{item_id}", fileMarkers("2", 5));
    v2Recorder.answer("PUT /api/v2/markers/files/{file_id}", fileMarkers(fileId, 5));
    v2Recorder.answer("GET /api/v2/admin/markers/items/{id}/history", { history: [] });
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <MarkerEditor itemId="movie" open onOpenChange={() => {}} />
      </QueryClientProvider>,
    );

    await userEvent.clear(await screen.findByLabelText("Intro start"));
    await userEvent.type(screen.getByLabelText("Intro start"), "0:05");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(v2Recorder.writes()).toHaveLength(1));
    expect(v2Recorder.writes()[0]).toMatchObject({
      path: `/api/v2/markers/files/${fileId}`,
      body: { intro: { start_seconds: 5, end_seconds: 30 } },
    });
    expect(v2Recorder.callsOf("PUT /api/v2/markers/items/{item_id}")).toHaveLength(0);
  });
});
