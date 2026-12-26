// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

import { v2 } from "@/api/v2/request";
import { AccountSignInSection } from "./AccountSignInSection";

const leave = vi.hoisted(() => vi.fn());

vi.mock("@/hooks/useAuth", () => ({
  useAuth: () => ({ providers: [LOCAL, OIDC], isImpersonating: false }),
}));
vi.mock("@/api/v2/request", async (original) => ({
  ...(await original<typeof import("@/api/v2/request")>()),
  v2: vi.fn(),
}));
vi.mock("@/lib/externalSignIn", async (original) => ({
  ...(await original<typeof import("@/lib/externalSignIn")>()),
  leaveForProvider: leave,
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn() } }));

const LOCAL = { id: "local", mode: "credentials", display_name: "Silo account", default: true };
const OIDC = {
  id: "plugin:5:oidc",
  installation_id: "5",
  mode: "oauth",
  display_name: "Company SSO",
  default: false,
};
const LDAP = {
  id: "plugin:6:ldap",
  installation_id: "6",
  mode: "credentials",
  display_name: "Directory",
  default: false,
};
const TAILSCALE = {
  id: "plugin:7:tailscale",
  installation_id: "7",
  mode: "network",
  display_name: "Tailscale",
  default: false,
  network_identity: { display_name: "Alice Example", username: "alice@example.test" },
};
const IDENTITY = {
  id: "4",
  installation_id: "5",
  provider_id: "plugin:5:oidc",
  provider_name: "Company SSO",
  username: "alice",
  email: "alice@example.test",
  display_name: "Alice",
  linked_at: "2026-01-02T03:04:05.678Z",
  last_sign_in_at: new Date(Date.now() - 3 * 3_600_000).toISOString() as string | null,
  last_checked_at: new Date(Date.now() - 3_600_000).toISOString() as string | null,
};

let identities: Array<typeof IDENTITY>;
let passwordAllowed: boolean;
let failures: Record<string, unknown>;
const calls: Array<{ op: string; options?: unknown }> = [];

beforeEach(() => {
  auth.providers = [LOCAL, OIDC];
  auth.isImpersonating = false;
  identities = [];
  passwordAllowed = true;
  failures = {};
  calls.length = 0;
  vi.mocked(v2).mockImplementation(((op: string, options?: unknown) => {
    calls.push({ op, options });
    switch (op) {
      case "GET /api/v2/account/identities":
        // The server's rule: another identity, or a password it still accepts.
        return Promise.resolve({
          items: identities,
          can_unlink: identities.length > 0 && (identities.length > 1 || passwordAllowed),
        });
      case "GET /api/v2/account/password/capability":
        return Promise.resolve({
          revision: "1",
          state: "available",
          allowed: true,
          requires_current_password: true,
          minimum_password_length: 8,
          maximum_password_bytes: 72,
        });
      case "POST /api/v2/account/identities/link-ticket":
        return Promise.resolve({ ticket: "t-1", expires_at: "2026-01-02T03:09:05.678Z" });
      case "POST /api/v2/account/identities/link-start":
        return Promise.resolve({ authorize_url: "https://id.example.test/authorize?state=s" });
    }
    return Promise.reject(new Error(`unexpected ${op}`));
  }) as never);
});
afterEach(() => {
  cleanup();
  leave.mockReset();
});

function mount() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/settings/account"]}>
        <AccountSignInSection />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const opCalls = (op: string) => calls.filter((call) => call.op === op);

it("shows the linked identity and keeps it when it is the only way in", async () => {
  identities = [IDENTITY];
  passwordAllowed = false;
  mount();
  await screen.findByText("alice · alice@example.test");
  expect(screen.getByText("Company SSO")).toBeTruthy();
  expect(
    screen.getByText(/^Connected .+ · Last sign-in 3h ago · Last checked 1h ago$/),
  ).toBeTruthy();
  await screen.findByText("This is how you sign in to this account, so it stays connected.");
  expect(screen.queryByRole("button", { name: "Disconnect" })).toBeNull();
  // One provider, already linked: nothing to connect.
  expect(screen.queryByRole("button", { name: /Connect/ })).toBeNull();
});

it("disconnects while the local password still signs in", async () => {
  identities = [IDENTITY];
  mount();
  fireEvent.click(await screen.findByRole("button", { name: "Disconnect" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(within(dialog).getByText("Disconnect Company SSO?")).toBeTruthy();
  fireEvent.click(within(dialog).getByRole("button", { name: "Disconnect" }));
  await waitFor(() => expect(toastSuccess).toHaveBeenCalledWith("Disconnected Company SSO"));
  expect(opCalls("DELETE /api/v2/account/identities/{id}")[0]?.options).toEqual({
    path: { id: "4" },
    profileContext: undefined,
    retryAuthentication: false,
  });
  await screen.findByRole("button", { name: "Connect Company SSO" });
});

it("explains the server's refusal to remove the last sign-in method", async () => {
  identities = [IDENTITY];
  failures["DELETE /api/v2/account/identities/{id}"] = problem("last_sign_in_method", 409);
  mount();
  fireEvent.click(await screen.findByRole("button", { name: "Disconnect" }));
  const dialog = await screen.findByRole("alertdialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "Disconnect" }));
  expect((await within(dialog).findByRole("alert")).textContent).toBe(
    "Company SSO is the only way to sign in to your account, so it can't be disconnected. Ask an admin to set a Silo password for you first.",
  );
});

async function openOAuthConnect() {
  mount();
  fireEvent.click(await screen.findByRole("button", { name: "Connect Company SSO" }));
  fireEvent.change(screen.getByLabelText("Silo password"), { target: { value: "local pw" } });
  fireEvent.click(screen.getByRole("button", { name: "Continue to Company SSO" }));
}

it("connects an OAuth provider after the local password, in this browser", async () => {
  await openOAuthConnect();
  await waitFor(() =>
    expect(leave).toHaveBeenCalledWith("https://id.example.test/authorize?state=s"),
  );
  expect(opCalls("POST /api/v2/account/identities/link-ticket")[0]?.options).toEqual({
    body: { installation_id: "5", password: "local pw" },
    profileContext: undefined,
    retryAuthentication: false,
  });
  expect(opCalls("POST /api/v2/account/identities/link-start")[0]?.options).toEqual({
    body: { link_ticket: "t-1", next: "/settings/account" },
    profileContext: undefined,
    retryAuthentication: false,
  });
});
