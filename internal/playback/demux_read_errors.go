package playback

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/Silo-Server/silo-server/internal/fspath"
)

// ffmpegDemuxErrorLine starts the line FFmpeg logs when reading its input
// fails with anything other than end of file: a disk that drops out, an I/O
// error, a network source that closes early. FFmpeg then finishes the output
// as though the input had ended there and exits 0, so this line is the only
// sign that the output stops short of the source. FFmpeg 7.1.4 (the
// jellyfin-ffmpeg build) and 9.0.2 both behave this way.
const ffmpegDemuxErrorLine = "Error during demuxing"

// ffmpegInvalidData is FFmpeg's text for AVERROR_INVALIDDATA.
const ffmpegInvalidData = "Invalid data found when processing input"

// ffmpegHTTPError starts FFmpeg's texts for an HTTP error status, which a
// relayed input can answer a read with.
const ffmpegHTTPError = "Server returned "

// sourceReadErrors are the errors a read of a source fails with when its disk,
// network share or relay does.
var sourceReadErrors = []syscall.Errno{
	syscall.EIO, syscall.ESTALE, syscall.ETIMEDOUT,
	syscall.ENOTCONN, syscall.ECONNRESET, syscall.ECONNABORTED,
	syscall.EHOSTDOWN, syscall.EHOSTUNREACH, syscall.ENETUNREACH,
	syscall.ENODEV, syscall.ENXIO, syscall.ENOENT, syscall.EACCES, syscall.EBADF,
}

// linuxReadErrors are more of them, as text: not every platform Silo builds for
// has ENODATA (a bad sector) and EREMOTEIO (a fault on an NFS server).
var linuxReadErrors = []string{"No data available", "Remote I/O error"}

// partialFileOffset matches the line FFmpeg's MP4 demuxer logs when it can't
// seek to a position, and captures that position.
var partialFileOffset = regexp.MustCompile(`offset 0x([0-9a-f]+): partial file`)

// demuxReadFailed reports whether a demux error (see ffmpegDemuxErrorLine)
// came from a failed read of the source rather than from its content. reason
// is the error's text, and before what FFmpeg logged ahead of it.
//
// Only known read errors count. FFmpeg's demuxers stop on damaged or
// unsupported content with many other errors, "Cannot allocate memory" for a
// damaged packet size and "Invalid argument" for joined Ogg files among them.
// They stop at the same place every time, so what comes before it is all a
// prepared file can ever hold.
//
// The MP4 demuxer also reports invalid data when a seek fails because the
// source can't be read. The seek's target tells the two apart: only damage or
// a cut-off file points past the end of the source.
//
// Not covered: a read that fails inside a fragment's header can end as invalid
// data with no seek logged, which looks like damage.
func demuxReadFailed(ctx context.Context, before, reason, input string) bool {
	if strings.HasPrefix(reason, ffmpegHTTPError) || slices.Contains(linuxReadErrors, reason) || slices.ContainsFunc(sourceReadErrors, func(e syscall.Errno) bool {
		// Both texts are the C library's, which Go puts in lower case.
		return strings.EqualFold(reason, e.Error())
	}) {
		return true
	}
	seeks := partialFileOffset.FindAllStringSubmatch(before, -1)
	if reason != ffmpegInvalidData || len(seeks) == 0 {
		return false
	}
	target, err := strconv.ParseInt(seeks[len(seeks)-1][1], 16, 64)
	if err != nil {
		// Too large for any file.
		return false
	}
	source, err := fspath.StatContext(ctx, input)
	return err != nil || target < source.Size()
}
