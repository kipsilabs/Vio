package debugserver

import (
	"net"
	"runtime"
	"testing"
)

// TestMemoryProfilingFollowsTheListener: a process without the listener
// samples nothing, and one with it samples at the rate Go started with, or
// what was allocated before main would be weighed wrongly.
func TestMemoryProfilingFollowsTheListener(t *testing.T) {
	t.Cleanup(func() { runtime.MemProfileRate = startupRate })
	if startupRate == 0 {
		t.Fatal("Go started without heap profile sampling")
	}
	SetMemoryProfiling(false)
	if runtime.MemProfileRate != 0 {
		t.Fatalf("rate without the listener = %d, want 0", runtime.MemProfileRate)
	}
	SetMemoryProfiling(true)
	if runtime.MemProfileRate != startupRate {
		t.Fatalf("rate with the listener = %d, want %d", runtime.MemProfileRate, startupRate)
	}

	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	if _, err := Start(Config{Listen: taken.Addr().String()}, "test"); err == nil {
		t.Fatal("Start on a taken port succeeded")
	}
	if runtime.MemProfileRate != 0 {
		t.Fatalf("rate after the listener failed to start = %d, want 0", runtime.MemProfileRate)
	}
}

func TestResolveStartupRateDistinguishesDeferredFromExplicitZero(t *testing.T) {
	if got := resolveStartupRate(0, true); got != defaultMemProfileRate {
		t.Fatalf("resolveStartupRate(0, deferred=true) = %d, want %d", got, defaultMemProfileRate)
	}
	if got := resolveStartupRate(0, false); got != 0 {
		t.Fatalf("resolveStartupRate(0, deferred=false) = %d, want 0 (respect explicit GODEBUG=memprofilerate=0)", got)
	}
	if got := resolveStartupRate(128*1024, false); got != 128*1024 {
		t.Fatalf("resolveStartupRate(128KiB, false) = %d, want %d", got, 128*1024)
	}
}

func TestSetMemoryProfilingToggle(t *testing.T) {
	origRate := runtime.MemProfileRate
	origStartup := startupRate
	t.Cleanup(func() {
		runtime.MemProfileRate = origRate
		startupRate = origStartup
	})

	startupRate = resolveStartupRate(0, true)
	SetMemoryProfiling(false)
	if runtime.MemProfileRate != 0 {
		t.Fatalf("MemProfileRate after off = %d, want 0", runtime.MemProfileRate)
	}
	SetMemoryProfiling(true)
	if runtime.MemProfileRate != defaultMemProfileRate {
		t.Fatalf("MemProfileRate after on (deferred) = %d, want %d", runtime.MemProfileRate, defaultMemProfileRate)
	}

	startupRate = resolveStartupRate(0, false)
	SetMemoryProfiling(true)
	if runtime.MemProfileRate != 0 {
		t.Fatalf("MemProfileRate after on (explicit zero) = %d, want 0", runtime.MemProfileRate)
	}
}
