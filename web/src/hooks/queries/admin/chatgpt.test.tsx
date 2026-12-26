import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import {
  setAccessToken,
  setProfileId,
  setProfileToken,
  StaleApiRequestContextError,
} from "@/api/client";
import {
  useCompleteChatGPTLogin,
  useSelectChatGPTAccount,
  useAdminAICapabilities,
  useChatGPTStatus,
  useChatGPTModels,
} from "./chatgpt";
import { captureProfileRequestContext } from "@/api/client";
import { adminAuthorityScope } from "@/api/v2/adminAuthority";
import { adminSettingsKey } from "@/api/v2/adminSettingsSnapshot";
import { metadataAIStatusKey, useMetadataAIStatus } from "../metadataAI";

const request = vi.hoisted(() => vi.fn());
vi.mock("@/api/v2/request", () => ({ v2: request }));
afterEach(() => vi.unstubAllGlobals());
beforeEach(() => {
  request.mockReset();
  setAccessToken("account-a");
  setProfileId("profile-a");
  setProfileToken(null);
});

it("keeps bearer and PIN credentials out of query keys while fencing PIN changes", async () => {
  setAccessToken("synthetic-bearer-secret");
  setProfileToken("synthetic-pin-secret");
  request.mockResolvedValue({});
  const client = new QueryClient();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { rerender } = renderHook(
    () => {
      useAdminAICapabilities("gpt-6-luna");
      useChatGPTStatus(false);
      useChatGPTModels("account-a", true);
    },
    { wrapper },
  );
  await waitFor(() => expect(request).toHaveBeenCalledTimes(3));
  const oldKeys = client
    .getQueryCache()
    .getAll()
    .map((q) => q.queryKey);
  expect(JSON.stringify(oldKeys)).not.toContain("synthetic-bearer-secret");
  expect(JSON.stringify(oldKeys)).not.toContain("synthetic-pin-secret");
  expect(request.mock.calls[0]?.[1]?.profileContext).toMatchObject({
    accessToken: "synthetic-bearer-secret",
    profileToken: "synthetic-pin-secret",
  });
  setProfileToken("next-pin-secret");
  rerender();
  await waitFor(() => expect(request).toHaveBeenCalledTimes(6));
  const nextKeys = client
    .getQueryCache()
    .getAll()
    .map((q) => q.queryKey);
  expect(nextKeys).toHaveLength(6);
  expect(JSON.stringify(nextKeys)).not.toContain("next-pin-secret");
});

it.each([
  ["completed login", useCompleteChatGPTLogin, false, true],
  ["selection", useSelectChatGPTAccount, false, true],
  ["disconnect", useDisconnectChatGPTAccount, true, false],
] as const)(
  "refreshes viewer translation readiness after %s",
  async (_name, hook, before, after) => {
    const client = new QueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    let ready: boolean = before;
    request.mockImplementation(async (operation) => {
      if (operation === "GET /api/v2/capabilities/metadata-ai") {
        return { state: ready ? "available" : "not_configured", on_view: "button" };
      }
      ready = after;
      return {};
    });
    const { result } = renderHook(
      () => ({ capability: useMetadataAIStatus(), connection: hook() }),
      { wrapper },
    );
    await waitFor(() => expect(result.current.capability.data?.enabled).toBe(before));
    await act(async () => {
      await result.current.connection.mutateAsync("fixture");
    });
    await waitFor(() => expect(result.current.capability.data?.enabled).toBe(after));
    expect(
      request.mock.calls.filter(
        ([operation]) => operation === "GET /api/v2/capabilities/metadata-ai",
      ),
    ).toHaveLength(2);
  },
);

it.each([
  ["selection", useSelectChatGPTAccount],
  ["completed login", useCompleteChatGPTLogin],
] as const)("refreshes persisted model settings after %s", async (_name, hook) => {
  const client = new QueryClient();
  const invalidate = vi.spyOn(client, "invalidateQueries");
  request.mockResolvedValue({});
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result } = renderHook(
    () => {
      const mutation = hook();
      return { mutateAsync: (input: string): Promise<unknown> => mutation.mutateAsync(input) };
    },
    { wrapper },
  );
  await act(async () => {
    await result.current.mutateAsync("fixture");
  });
  expect(invalidate).toHaveBeenCalledWith({
    queryKey: adminSettingsKey(captureProfileRequestContext()!),
    exact: true,
  });
});

it.each([
  ["selection", useSelectChatGPTAccount],
  ["completed login", useCompleteChatGPTLogin],
] as const)("uses transaction-owned welcome metadata for %s", async (_name, hook) => {
  const client = new QueryClient();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result } = renderHook(hook, { wrapper });
  for (const firstConnection of [true, false]) {
    request.mockImplementation(async (_operation, options) => {
      options.onResponse(
        new Response(null, {
          status: 204,
          headers: {
            "X-Silo-Settings-Before-ETag": "before",
            "X-Silo-Settings-After-ETag": "after",
            "X-Silo-ChatGPT-First-Connection": String(firstConnection),
          },
        }),
      );
    });
    await act(async () => {
      await expect(result.current.mutateAsync("fixture")).resolves.toMatchObject({
        beforeETag: "before",
        afterETag: "after",
        firstConnection,
      });
    });
  }
});

it.each([
  ["start", useStartChatGPTLogin],
  ["complete", useCompleteChatGPTLogin],
  ["select", useSelectChatGPTAccount],
] as const)(
  "rejects a stale %s result without invalidating the next authority",
  async (_name, hook) => {
    const client = new QueryClient();
    const invalidate = vi.spyOn(client, "invalidateQueries");
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    let resolve!: (value: object) => void;
    request.mockImplementation(
      () =>
        new Promise((done) => {
          resolve = done;
        }),
    );
    const { result, rerender } = renderHook(
      () => {
        const mutation = hook();
        return { mutateAsync: (input: string): Promise<unknown> => mutation.mutateAsync(input) };
      },
      { wrapper },
    );
    let pending!: Promise<unknown>;
    act(() => {
      pending = result.current.mutateAsync("fixture");
    });
    const rejected = expect(pending).rejects.toBeInstanceOf(StaleApiRequestContextError);
    await vi.waitFor(() => expect(request).toHaveBeenCalledOnce());
    expect(request.mock.calls[0]?.[1]).toMatchObject({
      profileContext: { profileId: "profile-a", accessToken: "account-a" },
    });
    setProfileId("profile-b");
    rerender();
    await act(async () => {
      resolve({});
      await rejected;
    });
    expect(invalidate).not.toHaveBeenCalled();
  },
);
