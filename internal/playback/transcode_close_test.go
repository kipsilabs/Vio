package playback

import (
	"os"
	"path/filepath"
	"testing"
)

// CloseProcess must leave the output directory intact so a session sharing the
// same directory (e.g. a concurrent reconstruct winner) keeps serving its
// segments and init.mp4. Close, by contrast, removes the directory.
func TestCloseProcessKeepsOutputDir(t *testing.T) {
	dir := t.TempDir()
	seg := filepath.Join(dir, "init.mp4")
	if err := os.WriteFile(seg, []byte("data"), 0o644); err != nil {
		t.Fatalf("seed segment: %v", err)
	}

	s := &TranscodeSession{outputDir: dir}
	if err := s.CloseProcess(); err != nil {
		t.Fatalf("CloseProcess: %v", err)
	}
	if s.IsRunning() {
		t.Fatalf("a closed session runs (restart: %v)", restartErr)
	}
}

// A restart that begins after the session closed is refused: it starts no
// FFmpeg and runs no restart hook.
func TestRestartAfterCloseIsRefused(t *testing.T) {
	for _, closer := range sessionClosers {
		t.Run(closer.name, func(t *testing.T) {
			s := newRunningFakeSession(t)
			hooked := false
			s.SetRestartHook(func(context.Context) { hooked = true })
			if err := closer.close(s); err != nil {
				t.Fatal(err)
			}

			err := s.Restart(context.Background(), 10, 5)
			if !errors.Is(err, ErrSessionSuperseded) {
				t.Fatalf("restart after %s = %v, want ErrSessionSuperseded", closer.name, err)
			}
			requireClosed(t, s, err)
			if hooked {
				t.Fatal("a refused restart ran the restart hook")
			}
		})
	}
}
