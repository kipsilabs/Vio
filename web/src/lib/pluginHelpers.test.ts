import { describe, expect, it } from "vitest";

import { pluginResourceLinks, safeExternalURL } from "./pluginPresentation";

describe("pluginPresentation", () => {
  it("only allows http and https links", () => {
    expect(safeExternalURL("https://example.com/x")).toBe("https://example.com/x");
    expect(safeExternalURL("javascript:alert(1)")).toBeUndefined();
    expect(safeExternalURL("data:text/html,x")).toBeUndefined();
    expect(safeExternalURL("not a url")).toBeUndefined();
    expect(
      pluginResourceLinks(undefined, "https://github.com/Silo-Server/x").map((l) => l.label),
    ).toEqual(["Source code"]);
    // A rejected presentation URL falls back to the repository URL.
    expect(
      pluginResourceLinks(
        {
          display_name: "",
          summary: "",
          description_markdown: "",
          setup_markdown: "",
          homepage_url: "",
          source_url: "javascript:alert(1)",
          support_url: "",
          changelog_url: "",
          publisher_name: "",
          publisher_url: "",
          license_spdx: "",
        },
        "https://github.com/Silo-Server/x",
      ),
    ).toEqual([{ label: "Source code", url: "https://github.com/Silo-Server/x" }]);
  });
});

function installation(overrides: Partial<PluginInstallation> = {}): PluginInstallation {
  return {
    id: 1,
    repository_id: 1,
    plugin_id: "silo.test",
    version: "1.0.0",
    install_path: "/plugins/test",
    signature: { state: "unsigned" },
    connection_check_supported: false,
    enabled: true,
    runtime: { resident: false, state: "stopped", restart_count: 0 },
    source_kind: "silo",
    updates_paused: false,
    capabilities: [],
    global_config_schema: [],
    user_config_schema: [],
    routes: [],
    assets: [],
    global_configs: [],
    auth_bindings: [],
    task_bindings: [],
    update_policy: "auto",
    ...overrides,
  };
}

const PRESENTATION_STUB = {
  display_name: "",
  summary: "",
  description_markdown: "",
  setup_markdown: "",
  homepage_url: "",
  source_url: "",
  support_url: "",
  changelog_url: "",
  publisher_name: "",
  publisher_url: "",
  license_spdx: "",
};

const REQUIRED_ACCOUNT = [{ key: "account", title: "Account", json_schema: "{}", required: true }];
