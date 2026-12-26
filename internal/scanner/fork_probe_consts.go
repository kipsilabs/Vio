package scanner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/processmetrics"
)

// Compatibility definitions for the fork's virtual-media and probe helpers,
// which upstream's refactored probe code no longer defines at package scope.
const (
	ffprobePrintFormatFlag  = "-print_format"
	ffprobeJSONFormat       = "json"
	ffprobeShowFormatFlag   = "-show_format"
	ffprobeShowStreamsFlag  = "-show_streams"
	ffprobeShowChaptersFlag = "-show_chapters"
)

const (
	maxFFprobeStreams  = 256
	maxFFprobeChapters = 10000

	probeAnalyzeDuration = "10M"
	probeSizeLimit       = "32M"

	ffprobeErrorLevel        = "error"
	probeSizeFlag            = "-probesize"
	probeAnalyzeDurationFlag = "-analyzeduration"
)

// nonVirtualFileSQL excludes provider-backed rows from local-file passes.
const nonVirtualFileSQL = `
	  AND mf.file_path NOT LIKE 'virtual://%'
	  AND COALESCE(mf.container, '') <> 'virtual'`

func isVirtualMediaFile(file *models.MediaFile) bool {
	return file != nil &&
		(strings.HasPrefix(file.FilePath, "virtual://") || strings.EqualFold(file.Container, "virtual"))
}

func isLocalFilesystemFile(file *models.MediaFile) bool {
	if file == nil || isVirtualMediaFile(file) {
		return false
	}
	path := strings.TrimSpace(file.FilePath)
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return false
	}
	return filepath.IsAbs(path)
}

func runFFprobeBounded(ctx context.Context, parent context.Context, ffprobePath, filePath string, args []string, limits probeLimits) ([]byte, error) {
	cmd := toolCommandContext(ctx, ffprobePath, args...)
	cmd.WaitDelay = limits.waitDelay

	output := &boundedProbeBuffer{limit: maxFFprobeOutputBytes}
	cmd.Stdout = output
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		processmetrics.Record(processmetrics.Probe, cmd.ProcessState, err, ctx.Err())
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) == 0 {
			exitErr.Stderr = stderr.Bytes()
		}
		// A producer may receive SIGPIPE after the bounded writer rejects its
		// output, so the process error can mask the writer's sentinel.
		if output.overflow || errors.Is(err, errFFprobeOutputTooLarge) {
			return nil, errFFprobeOutputTooLarge
		}
		if probeTimedOut(parent, ctx) {
			return nil, fmt.Errorf("%w: no result for %s within %s", errProbeTimeout, filePath, limits.probe)
		}
		return nil, fmt.Errorf("ffprobe failed for %s: %w", filePath, err)
	}
	if output.overflow {
		return nil, errFFprobeOutputTooLarge
	}
	processmetrics.Record(processmetrics.Probe, cmd.ProcessState, nil, ctx.Err())
	return output.Bytes(), nil
}

func virtualSourceExpectsAudio(file *models.MediaFile) bool {
	if file == nil {
		return false
	}
	if strings.TrimSpace(file.CodecAudio) != "" {
		return true
	}
	return len(file.AudioTracks) > 0
}
