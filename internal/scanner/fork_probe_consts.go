package scanner

import (
	"path/filepath"
	"strings"

	"github.com/Silo-Server/silo-server/internal/models"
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
