// @vitest-environment node

import { describe, expect, it } from "vitest";
import type { StreamNode } from "@/api/types";
import {
  HW_ACCEL_INHERIT,
  describeNodeDrain,
  hwDeviceSyntaxChanges,
  nodeUsesCUDADevices,
} from "./adminNodesPresentation";

function makeNode(overrides: Partial<StreamNode> = {}): StreamNode {
  return {
    id: 1,
    name: "transcode-1",
    type: "transcode",
    url: "http://10.0.0.5:8082",
    enabled: true,
    healthy: true,
    active_jobs: 0,
    group: null,
    max_jobs: null,
    max_bandwidth_kbps: null,
    egress_kbps: 0,
    last_health_check: "2026-08-26T11:59:50Z",
    created_at: "2026-08-01T00:00:00Z",
    ...overrides,
  };
}

describe("nodeUsesCUDADevices", () => {
  // Auto is not inheritance: it tells this node to detect against its own
  // hardware, so what the cluster names says nothing about what it will run.
  // Reading the cluster there would switch a node whose Auto resolves QSV to
  // CUDA syntax and throw away a valid render-path override.
  it("keeps an explicit auto on the node's own resolution", () => {
    const qsv = makeNode({ capabilities: { resolved: "qsv" } });
    expect(nodeUsesCUDADevices(qsv, "auto", "nvenc")).toBe(false);
    const nvenc = makeNode({ capabilities: { resolved: "nvenc" } });
    expect(nodeUsesCUDADevices(nvenc, "auto", "qsv")).toBe(true);
  });
});

describe("hwDeviceSyntaxChanges", () => {
  // Under an NVENC cluster, giving up a QSV override means the device value has
  // to be a CUDA identity — the render path it holds cannot become one.
  it("reports a crossing when inheritance flips the syntax", () => {
    const node = makeNode({
      capabilities: { resolved: "qsv" },
      hw_accel_override: "qsv",
      hw_device_override: "/dev/dri/renderD128",
    });
    expect(hwDeviceSyntaxChanges(node, "qsv", HW_ACCEL_INHERIT, "nvenc")).toBe(true);
    expect(hwDeviceSyntaxChanges(node, HW_ACCEL_INHERIT, "qsv", "nvenc")).toBe(true);
  });

  // Both name render paths, so the value the operator typed still means what it
  // meant. Dropping it here would be losing work for nothing.
  it("reports no crossing between two render-device backends", () => {
    const node = makeNode({ capabilities: { resolved: "qsv" } });
    expect(hwDeviceSyntaxChanges(node, "qsv", "vaapi", "qsv")).toBe(false);
  });

  // The whole reason this takes both selections: the cluster setting is absent
  // on the first render and arrives with the query. Nothing the operator did
  // changed, so nothing may be erased.
  it("reports no crossing when only the cluster setting arrives", () => {
    const node = makeNode({ capabilities: { resolved: "qsv" } });
    expect(hwDeviceSyntaxChanges(node, HW_ACCEL_INHERIT, HW_ACCEL_INHERIT, undefined)).toBe(false);
    expect(hwDeviceSyntaxChanges(node, HW_ACCEL_INHERIT, HW_ACCEL_INHERIT, "nvenc")).toBe(false);
  });
});

describe("capability report staleness from an unconfirmed hash", () => {
  const base = {
    id: 1,
    name: "gpu-1",
    type: "transcode",
    url: "http://gpu-1",
    enabled: true,
    healthy: true,
    created_at: "2026-08-28T00:00:00Z",
    last_health_check: "2026-08-28T00:00:00Z",
    capabilities_refreshed_at: "2026-08-28T00:00:00Z",
    capabilities: { resolved: "qsv" },
  } as unknown as StreamNode;

  // A failing refetch leaves the two hashes apart while the health check goes on
  // succeeding every 30 seconds, so the timestamp says fresh about an inventory
  // the node has already contradicted.
  it("marks a report stale when the node advertises a different hash", () => {
    const node = {
      ...base,
      capabilities_hash: "sha256:stored",
      advertised_capabilities_hash: "sha256:newer",
    } as StreamNode;
    const gpu = describeNodeGPU(node, Date.parse("2026-08-28T00:00:10Z"));
    expect(gpu.kind === "reported" && gpu.stale).toBe("contradicted");
  });

  // A node downgraded to a build that predates capability reports answers health
  // checks with no hash at all. It is not confirming the stored inventory any
  // more than a mismatching node is, and the timestamp rule alone would present
  // that inventory as current for as long as the node keeps answering.
  it("marks a report stale when a checked node advertises no hash", () => {
    const node = {
      ...base,
      capabilities_hash: "sha256:stored",
      advertised_capabilities_hash: "",
    } as StreamNode;
    const gpu = describeNodeGPU(node, Date.parse("2026-08-28T00:00:10Z"));
    expect(gpu.kind === "reported" && gpu.stale).toBe("unreported");
  });

  // A node that never advertises one — an older build — keeps the timestamp rule.
  it("falls back to the health-check age when no hash is advertised", () => {
    const node = { ...base, capabilities_hash: "sha256:stored" } as StreamNode;
    const fresh = describeNodeGPU(node, Date.parse("2026-08-28T00:00:10Z"));
    expect(fresh.kind === "reported" && fresh.stale).toBe(null);
    const aged = describeNodeGPU(node, Date.parse("2026-08-28T00:20:00Z"));
    expect(aged.kind === "reported" && aged.stale).toBe("unconfirmed");
  });
});

// Everything the redesigned page draws a bar from. A bar is a stronger claim
// than a number: it says "this much of what is available", so every reading
// that has no denominator — or that nothing measured — has to arrive with no
// fill at all rather than a fill of zero, which on screen is an idle node.
describe("load meter fills", () => {
  it("gives an unmeasured reading no fill rather than a fill of zero", () => {
    const system = describeNodeSystem(
      makeNode({ last_stats: { system: { cpu_pct: 0, mem_total_mb: 0, disks: [] } } }),
    );

    expect(system).toMatchObject({
      kind: "reported",
      // A real zero still fills — it was measured, and the node is idle.
      cpu: { value: "0%", detail: "", muted: false, fill: 0 },
      memory: {
        value: "—",
        muted: true,
        fill: null,
        title: "This sample carries no memory reading.",
      },
      disk: {
        value: "—",
        muted: true,
        fill: null,
        title: "This sample carries no disk reading.",
      },
      network: {
        value: "—",
        muted: true,
        fill: null,
        title: "This sample carries no network reading.",
      },
    });
  });

  it("gives a GPU nothing could measure no engine fill", () => {
    const capabilities = {
      resolved: "vaapi",
      render_devices: ["/dev/dri/renderD128", "/dev/dri/renderD129"],
    };
    const presentation = describeNodeGPU(
      makeNode({
        capabilities,
        last_stats: {
          gpu: [
            { device: "/dev/dri/renderD128", video_busy_pct: 0, source: "fdinfo" },
            { device: "/dev/dri/renderD129", video_busy_pct: 0, source: "unavailable" },
          ],
        },
      }),
      NOW,
    );

    expect(presentation.kind === "reported" && presentation.live.map((d) => d.busyFill)).toEqual([
      0,
      null,
    ]);
  });
});

// A group is a co-location contract the planner enforces, not a label: a
// grouped transcode node takes work only while its whole group is healthy, and
// a group holding proxies of its own never falls back to another group's. So
// the filter's buckets are also failure domains, and these cover the parts an
// operator would act on.
describe("describeNodeGroups", () => {
  function grouped(id: number, group: string | null, overrides: Partial<StreamNode> = {}) {
    return makeNode({ id, name: `node-${id}`, group, ...overrides });
  }

  it("buckets by group, alphabetically, with the ungrouped leftover last", () => {
    const groups = describeNodeGroups([
      grouped(1, "rack-2"),
      grouped(2, null),
      grouped(3, "rack-1"),
      grouped(4, "rack-2"),
    ]);

    expect(groups.map((g) => [g.label, g.count])).toEqual([
      ["rack-1", 1],
      ["rack-2", 2],
      ["Ungrouped", 1],
    ]);
  });

  // The API trims a group before storing it, so two spellings that differ only
  // in whitespace are one group there and have to be one bucket here.
  it("treats whitespace-only differences as the same group", () => {
    const groups = describeNodeGroups([grouped(1, "rack-1"), grouped(2, "  rack-1  ")]);
    expect(groups).toHaveLength(1);
    expect(groups[0]?.count).toBe(2);
  });

  // Blank and null both mean ungrouped to the API; neither is a group label.
  it("folds a blank group into the ungrouped bucket", () => {
    const groups = describeNodeGroups([grouped(1, "   "), grouped(2, null)]);
    expect(groups.map((g) => [g.value, g.count])).toEqual([["", 2]]);
  });

  it("counts each type, because a group's capacity is bounded by its proxies", () => {
    const [group] = describeNodeGroups([
      grouped(1, "rack-1", { type: "proxy" }),
      grouped(2, "rack-1", { type: "transcode" }),
      grouped(3, "rack-1", { type: "transcode" }),
    ]);

    expect(group).toMatchObject({ proxies: 1, transcodes: 2, count: 3 });
    expect(group?.title).toContain("1 proxy node, 2 transcode nodes.");
    expect(group?.title).toContain("stays on one LAN");
  });

  it("marks a group whose enabled member is unhealthy as out of service", () => {
    const [group] = describeNodeGroups([
      grouped(1, "rack-1", { type: "proxy" }),
      grouped(2, "rack-1", { type: "transcode", healthy: false }),
    ]);

    expect(group?.degraded).toBe(true);
    expect(group?.title).toContain("Out of service");
  });

  // nodepool's groupHealth runs over the pools, which hold only enabled nodes:
  // switching a node off takes it out of the group rather than holding the
  // whole group down.
  it("does not hold a group down for a member that is switched off", () => {
    const [group] = describeNodeGroups([
      grouped(1, "rack-1", { type: "proxy" }),
      grouped(2, "rack-1", { type: "transcode", enabled: false, healthy: false }),
    ]);

    expect(group?.degraded).toBe(false);
  });

  // The ungrouped bucket is a leftover, not a group: its nodes are selected
  // individually, so there is no pairing for an unhealthy one to take down.
  it("never marks the ungrouped bucket degraded", () => {
    const [group] = describeNodeGroups([grouped(1, null, { healthy: false })]);
    expect(group).toMatchObject({ value: "", degraded: false });
    expect(group?.title).toContain("no group");
  });
});

describe("filterNodesByGroup", () => {
  const nodes = [
    makeNode({ id: 1, group: "rack-1" }),
    makeNode({ id: 2, group: "rack-2" }),
    makeNode({ id: 3, group: null }),
  ];

  // "" is the ungrouped bucket, which is a different selection from null — no
  // filter at all. Collapsing the two would make "Ungrouped" show everything.
  it("treats the empty group as the ungrouped bucket, not as no filter", () => {
    expect(filterNodesByGroup(nodes, "").map((n) => n.id)).toEqual([3]);
  });
});

describe("resource attribution", () => {
  it("keeps process RSS separate from Go heap and labels the cgroup scope", () => {
    const sample = describeResourceSample(
      {
        available: true,
        sampled_at: new Date(NOW).toISOString(),
        system: FULL_SAMPLE,
        attribution: {
          instance_id: "instance-a",
          sample_interval_seconds: 5,
          cpu: { available: true, scope: "cgroup" },
          memory: { available: true, scope: "cgroup" },
          process: { resident_bytes: 512 * 1024 ** 2, heap_live_bytes: 128 * 1024 ** 2 },
        },
      },
      NOW,
    );
    expect(sample).toMatchObject({
      kind: "sampled",
      stale: false,
      instanceID: "instance-a",
      cpu: { label: "Cgroup CPU" },
      memory: { label: "Cgroup RAM" },
      processMemory: { value: "512.0 MiB", fill: null },
      heapMemory: { value: "128.0 MiB", fill: null },
    });
  });

  it("shows unavailable readings as dashes and marks stalled samples stale", () => {
    const sample = describeResourceSample(
      {
        available: true,
        sampled_at: new Date(NOW - 20_000).toISOString(),
        system: FULL_SAMPLE,
        attribution: {
          sample_interval_seconds: 5,
          cpu: { available: false },
          memory: { available: false },
          process: {},
        },
      },
      NOW,
    );
    expect(sample).toMatchObject({
      kind: "sampled",
      stale: true,
      cpu: { muted: true },
      memory: { muted: true },
      processMemory: { muted: true },
      heapMemory: { muted: true },
    });
    expect(describeSystemStats(FULL_SAMPLE, { network: { available: false } }).network.muted).toBe(
      true,
    );
  });

  it("detects a stopped worker sampler without treating normal health polling as stale", () => {
    const node = makeNode({
      healthy: true,
      last_health_check: new Date(NOW).toISOString(),
      last_stats: {
        system: FULL_SAMPLE,
        sampled_at: new Date(NOW - 5000).toISOString(),
        attribution: { sample_interval_seconds: 5 },
      },
    });
    expect(describeNodeSystem(node, NOW + 30_000).kind).toBe("reported");
    node.last_stats!.sampled_at = new Date(NOW - 20_000).toISOString();
    expect(describeNodeSystem(node, NOW)).toMatchObject({ kind: "unreported", label: "Stale" });
  });

  it("treats an old GPU reading as stale even when the sample has no system block", () => {
    const gpu = [{ device: "/dev/dri/renderD128", source: "intel_gpu_top", video_busy_pct: 40 }];
    const reading = (sampledAt: string) =>
      describeNodeGPUBusy(
        makeNode({
          healthy: true,
          last_health_check: new Date(NOW).toISOString(),
          last_stats: { sampled_at: sampledAt, gpu },
        }),
        NOW,
      );

    expect(reading(new Date(NOW).toISOString())?.value).toBe("40%");
    expect(reading(new Date(NOW - 10 * 60_000).toISOString())).toBeNull();
  });
});

describe("describeNodeDrain", () => {
  it("says safe to stop only once the node reports it is drained", () => {
    expect(
      describeNodeDrain(makeNode({ drain_requested: true, drain_state: "drained" })),
    ).toMatchObject({ phase: "drained", label: "Drained · safe to stop" });
  });

  it("does not claim a drained state for a node that stopped answering", () => {
    expect(
      describeNodeDrain(
        makeNode({ healthy: false, drain_requested: true, drain_state: "drained" }),
      ),
    ).toMatchObject({ phase: "draining", label: "Draining · not answering" });
    expect(describeNodeDrain(makeNode({ healthy: false, drain_state: "none" }))).toBeNull();
  });
});
