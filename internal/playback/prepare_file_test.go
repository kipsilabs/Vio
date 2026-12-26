package playback

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Silo-Server/silo-server/internal/nodesource/nodesourcetest"
)

// prepareGPUCountSink records the NVENC workload count at each progress
// reading, which arrives while FFmpeg is still running.
type prepareGPUCountSink struct{ counts []int }

func (s *prepareGPUCountSink) PrepareProgress(PrepareProgress) {
	s.counts = append(s.counts, hwDeviceActiveCount(DefaultNVENCDevice))
}

// A download's encoder uses every core, so it must give way to playback. The
// fake FFmpeg runs its work in a child, as a wrapper script does, and that
// child has to run at the lower priority too.
func TestPrepareFileRunsBelowPlaybackPriority(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fake ffmpeg")
	}
	niceOf := func(pid string) string {
		out, err := exec.Command("ps", "-o", "nice=", "-p", pid).Output()
		if err != nil {
			t.Skipf("ps cannot report a nice value here: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	if own, err := strconv.Atoi(niceOf(strconv.Itoa(os.Getpid()))); err != nil || own >= prepareFileNice {
		t.Skipf("the test already runs at nice %d", own)
	}
	dir := t.TempDir()
	niceFile, script := filepath.Join(dir, "nice"), filepath.Join(dir, "ffmpeg")
	// PrepareFile sets the priority just after the start, so wait for it.
	if err := os.WriteFile(script, []byte(fmt.Sprintf(`#!/bin/sh
sh -c 'for i in $(seq 100); do n=$(ps -o nice= -p $$ | tr -d " "); [ "$n" = %d ] && break; sleep 0.05; done; echo "$n" > %s'
eval "touch \${$#}"
`, prepareFileNice, niceFile)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := PrepareFile(t.Context(), TranscodeOpts{
		InputPath: "/nonexistent/input.mkv", TargetCodecVideo: "h264", TargetCodecAudio: "aac", FFmpegPath: script, HWAccel: HWAccelNone,
	}, filepath.Join(dir, "artifact.mp4")); err != nil {
		t.Fatalf("PrepareFile: %v", err)
	}
	got, err := os.ReadFile(niceFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != strconv.Itoa(prepareFileNice) {
		t.Fatalf("the encoder's child ran at nice %s, want %d", got, prepareFileNice)
	}
}

// FFmpeg that can't finish reading its source still finalizes what it has and
// exits 0. That file must not become the artifact. A source FFmpeg can read
// but not parse to its end still prepares as far as it goes.
func TestPrepareFileStopsWhenTheSourceCannotBeRead(t *testing.T) {
	const demuxError = "[in#0/mov @ 0x1] Error during demuxing: "
	const invalidData = demuxError + "Invalid data found when processing input"
	for _, tt := range []struct {
		name         string
		stderr       string
		relayed      bool
		wantPrepared bool
	}{
		{name: "read error", stderr: demuxError + "Input/output error"},
		{name: "damaged data", stderr: invalidData, wantPrepared: true},
		{name: "content FFmpeg can't parse", stderr: demuxError + "Cannot allocate memory", wantPrepared: true},
		// The source is six bytes long.
		{name: "failed seek inside the source", stderr: "[mov @ 0x2] stream 0, offset 0x4: partial file\n" + invalidData, relayed: true},
		{name: "seek past the end of the source", stderr: "[mov @ 0x2] stream 0, offset 0x40: partial file\n" + invalidData, relayed: true, wantPrepared: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			input := filepath.Join(dir, "movie.mp4")
			stderrPath := filepath.Join(dir, "stderr.txt")
			logPath := filepath.Join(dir, "encodes.log")
			script := filepath.Join(dir, "ffmpeg")
			// Capability probes write no .part file and aren't counted.
			fake := "#!/bin/sh\n" +
				"for last; do :; done\n" +
				"case \"$last\" in\n" +
				"  *.part) printf x > \"$last\"; echo encode >> '" + logPath + "'; cat '" + stderrPath + "' >&2; exit 0 ;;\n" +
				"esac\n"
			for path, content := range map[string]string{input: "source", stderrPath: tt.stderr + "\n", script: fake} {
				if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tt.relayed {
				input = nodesourcetest.NewCore(t, input).Open(t).Input()
			}

			output := filepath.Join(dir, "artifact.mp4")
			err := PrepareFile(t.Context(), TranscodeOpts{
				InputPath:        input,
				FFmpegPath:       script,
				SourceVideoCodec: "hevc",
				TargetCodecVideo: "h264",
				TargetCodecAudio: "aac",
				HWAccel:          transcodeHWVideoToolbox,
				AudioTrackIndex:  -1,
			}, output)
			_, statErr := os.Stat(output)
			if (err == nil) != tt.wantPrepared || (statErr == nil) != tt.wantPrepared {
				t.Fatalf("PrepareFile() error = %v, artifact stat error = %v, want prepared %v", err, statErr, tt.wantPrepared)
			}
			encodes, readErr := os.ReadFile(logPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if got := strings.Count(string(encodes), "encode"); got != 1 {
				t.Fatalf("encodes = %d, want 1", got)
			}
		})
	}
}
