package plugins

import (
	"os/exec"
	"strings"
	"testing"
)

func TestGoToolchainAvailable(t *testing.T) {
	cmd := exec.Command("go", "version")
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("go toolchain not available: %v", err)
	}
	if !strings.Contains(string(out), "go version") {
		t.Fatalf("unexpected go version output: %q", strings.TrimSpace(string(out)))
	}
}
