package nodemetrics

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// fakeClock advances only when a test says so, so every rate in this package is
// computed against an interval the test chose rather than against however long
// the test machine happened to take.
type fakeClock struct{ at time.Time }

func newFakeClock() *fakeClock {
	return &fakeClock{at: time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) now() time.Time { return c.at }

func (c *fakeClock) advance(d time.Duration) { c.at = c.at.Add(d) }

// procTree builds a fake /proc under t.TempDir and returns its path.
type procTree struct {
	t    *testing.T
	root string
}

func newProcTree(t *testing.T) *procTree {
	t.Helper()
	return &procTree{t: t, root: t.TempDir()}
}

// write creates a file relative to the tree root, making parents as needed.
func (p *procTree) write(relPath, content string) {
	p.t.Helper()
	full := filepath.Join(p.root, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		p.t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		p.t.Fatalf("write %s: %v", full, err)
	}
}

// writeIdleHost lays down an idle one-core /proc/stat, an idle loadavg, 1 MiB
// of memory and no network interfaces.
func (p *procTree) writeIdleHost() {
	p.t.Helper()
	p.write("stat", "cpu  0 0 0 0 0 0 0 0\n")
	p.write("loadavg", "0 0 0 0/0 0\n")
	p.write("meminfo", "MemTotal: 1024 kB\n")
	p.write("net/dev", "")
}

// An unread sampler slows down instead of running nvidia-smi and reading procfs
// every five seconds for nobody. The readers that end the quiet spell must
// still see the host as it is now: one shared sample, with rates over a moment
// rather than the minute since the last one, or, when it does not come in
// time, the old sample shown as old.
func TestSamplingRestsUnreadAndAnswersFresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tree := newProcTree(t)
		tree.writeIdleHost()
		var passes atomic.Int64
		var wedged atomic.Bool
		s := newTestSampler(t, tree, nil, Options{Now: time.Now, RestUnread: true, DeviceSessions: func() map[string]int {
			passes.Add(1)
			return nil
		}})
		s.nvidiaBreaker = &sourceBreaker{name: "nvidia-smi"}
		s.runNVIDIASMI = func(ctx context.Context) ([]byte, error) {
			if wedged.Load() {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return []byte("0, GPU-1, 00000000:01:00.0, 0, 0, 0, 0, 0\n"), nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.Start(ctx)
		// expect lets d pass and checks how many samples it brought.
		seen := int64(0)
		expect := func(step string, d time.Duration, want int64) {
			t.Helper()
			time.Sleep(d) //nolint:forbidigo // synctest's fake clock drives the sampler.
			synctest.Wait()
			got := passes.Load() - seen
			seen += got
			if got != want {
				t.Fatalf("%s: %d samples, want %d", step, got, want)
			}
		}
		expect("startup", 7*time.Second, 2)
		expect("the first 5 minutes", 5*time.Minute-7*time.Second, 59)
		expect("unread for another 10 minutes", 10*time.Minute, 10)

		// Minutes of idling since the last sample.
		tree.write("stat", "cpu  0 0 0 60000 0 0 0 0\n")
		asked := time.Now()
		answers := make([]Snapshot, 3)
		var readers sync.WaitGroup
		for i := range answers {
			readers.Go(func() { answers[i] = s.Fresh(ctx) })
		}
		// The host turns busy only now.
		time.Sleep(freshWindow / 2) //nolint:forbidigo // synctest's fake clock, inside the measured window.
		tree.write("stat", "cpu  50 0 0 60000 0 0 0 0\n")
		readers.Wait()
		if took := time.Since(asked); took > freshTimeout {
			t.Errorf("the first readers waited %v, want at most %v", took, freshTimeout)
		}
		for _, answer := range answers {
			if answer.SampledAt.Before(asked) {
				t.Errorf("a reader got the sample from %v before it asked", asked.Sub(answer.SampledAt))
			}
			if answer.System.CPUPct != 100 {
				t.Errorf("CPU = %d%%, want the 100%% of the last moment, not an average since the last sample", answer.System.CPUPct)
			}
		}
		expect("three readers together", 0, 1)
		expect("minute after a read", time.Minute, 12)

		// Reads at the very moment an idle sample is due. Either may come first.
		for i := range int64(20) {
			time.Sleep(10*time.Minute + time.Second) //nolint:forbidigo // synctest's fake clock: unread again.
			tree.write("stat", fmt.Sprintf("cpu  %d 0 0 %d 0 0 0 0\n", 50*(i+1), 60_000*(i+2)))
			time.Sleep(time.Until(s.Snapshot().SampledAt.Add(idleInterval))) //nolint:forbidigo // synctest's fake clock, to the next sample.
			var answer Snapshot
			readers.Go(func() { answer = s.Fresh(ctx) })
			time.Sleep(freshWindow / 2) //nolint:forbidigo // synctest's fake clock, inside the measured window.
			tree.write("stat", fmt.Sprintf("cpu  %d 0 0 %d 0 0 0 0\n", 50*(i+2), 60_000*(i+2)))
			readers.Wait()
			if answer.System.CPUPct != 100 {
				t.Fatalf("read %d at a sample tick: CPU = %d%%, want the 100%% of the last moment", i, answer.System.CPUPct)
			}
		}

		time.Sleep(10*time.Minute + 30*time.Second) //nolint:forbidigo // synctest's fake clock: unread again, between two samples.
		wedged.Store(true)
		asked = time.Now()
		old := s.Fresh(ctx)
		if took := time.Since(asked); took != freshTimeout {
			t.Errorf("a read while nvidia-smi hangs took %v, want %v", took, freshTimeout)
		}
		if !old.SampledAt.Before(asked) || !old.Stale(time.Now()) {
			t.Errorf("the old sample, from %v before the read, does not say it is old", asked.Sub(old.SampledAt))
		}
	})
}

// newTestSampler wires a sampler onto a fake /proc with a fake clock and no
// real subprocess, statfs or hardware access.
func newTestSampler(t *testing.T, tree *procTree, clock *fakeClock, opts Options) *Sampler {
	t.Helper()
	if opts.Now == nil {
		opts.Now = clock.now
	}
	if opts.FFmpegChildren == nil {
		opts.FFmpegChildren = func() []int { return nil }
	}
	s := NewSampler(opts)
	s.goos = "linux"
	s.procDir = tree.root
	s.dxgPath = filepath.Join(tree.root, "dxg")
	// Point hostProcDir at a path that does not exist by default so tests are
	// deterministic regardless of whether the machine running them happens to
	// have a real /host/proc; tests that exercise the lxcfs override set this
	// explicitly to a tree that does.
	s.hostProcDir = filepath.Join(tree.root, "no-such-host-proc")
	// Every cgroup source is cleared, not just the ones a given test sets: these
	// default to real host paths, and on Linux a test that forgot one reads the
	// machine it is running on instead of its fixture.
	s.cgroupUsagePaths = nil
	s.cgroupCPUPaths = nil
	s.cgroupCPUSetPaths = nil
	s.statfs = func(string) (fsStats, error) { return fsStats{}, os.ErrNotExist }
	s.runNVIDIASMI = func(context.Context) ([]byte, error) { return nil, os.ErrNotExist }
	return s
}

// The exact JSON is a wire contract: node health responses, the admin resources
// endpoint, and the persisted last_stats column all carry this shape.
func TestSnapshotJSONShape(t *testing.T) {
	total := 71
	video, render := 63, 12
	vramUsed := int64(812)
	vramTotal := int64(8192)
	snapshot := Snapshot{
		Available: true,
		System: &SystemStats{
			CPUPct:     41,
			Load1:      3.2,
			Cores:      16,
			MemUsedMB:  9011,
			MemTotalMB: 32768,
			Disks: []DiskStats{
				{Path: "/transcode", UsedGB: 210, TotalGB: 500},
				{Path: "/media", UsedGB: 7100, TotalGB: 8000, Stale: true},
				{Path: "/gone", Unavailable: true},
			},
			NetRxBps: 1200000,
			NetTxBps: 98000000,
		},
		GPU: []GPUStats{{
			Device:        "/dev/dri/renderD128",
			Vendor:        "intel",
			Sessions:      2,
			VideoBusyPct:  &video,
			RenderBusyPct: &render,
			TotalBusyPct:  &total,
			VRAMUsedMB:    &vramUsed,
			VRAMTotalMB:   &vramTotal,
			Source:        SourceFdinfoNVIDIASMI,
		}},
	}

	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}

	system, ok := decoded["system"].(map[string]any)
	if !ok {
		t.Fatalf("system missing from %s", encoded)
	}
	for _, key := range []string{"cpu_pct", "load1", "cores", "mem_used_mb", "mem_total_mb", "disks", "net_rx_bps", "net_tx_bps"} {
		if _, ok := system[key]; !ok {
			t.Fatalf("system.%s missing from %s", key, encoded)
		}
	}
	disks := system["disks"].([]any)
	if _, ok := disks[0].(map[string]any)["stale"]; ok {
		t.Fatalf("stale emitted for a fresh disk: %s", encoded)
	}
	if stale, _ := disks[1].(map[string]any)["stale"].(bool); !stale {
		t.Fatalf("stale missing for a stale disk: %s", encoded)
	}
	if unavailable, _ := disks[2].(map[string]any)["unavailable"].(bool); !unavailable {
		t.Fatalf("unavailable missing: %s", encoded)
	}

	gpu := decoded["gpu"].([]any)[0].(map[string]any)
	for _, key := range []string{"device", "vendor", "sessions", "video_busy_pct", "render_busy_pct", "total_busy_pct", "vram_used_mb", "vram_total_mb", "source"} {
		if _, ok := gpu[key]; !ok {
			t.Fatalf("gpu.%s missing from %s", key, encoded)
		}
	}

	// Absent enrichment must be absent, not zero: an operator reading
	// total_busy_pct: 0 would conclude the GPU is idle when nothing measured it.
	bare, err := json.Marshal(Snapshot{Available: true, GPU: []GPUStats{{Device: "/dev/dri/renderD128", Source: SourceFdinfo}}})
	if err != nil {
		t.Fatal(err)
	}
	var bareDecoded map[string]any
	if err := json.Unmarshal(bare, &bareDecoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := bareDecoded["system"]; ok {
		t.Fatalf("system emitted when absent: %s", bare)
	}
	bareGPU := bareDecoded["gpu"].([]any)[0].(map[string]any)
	for _, key := range []string{"video_busy_pct", "render_busy_pct", "total_busy_pct", "vram_used_mb", "vram_total_mb", "vendor"} {
		if _, ok := bareGPU[key]; ok {
			t.Fatalf("gpu.%s emitted when absent: %s", key, bare)
		}
	}
}
