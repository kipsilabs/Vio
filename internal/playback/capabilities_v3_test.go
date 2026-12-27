package playback

import "testing"

func TestParseWxHResolution(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		wantW  int
		wantH  int
		wantOK bool
	}{
		{name: "1080p WxH", input: "1920x1080", wantW: 1920, wantH: 1080, wantOK: true},
		{name: "4K WxH", input: "3840x2160", wantW: 3840, wantH: 2160, wantOK: true},
		{name: "720p WxH", input: "1280x720", wantW: 1280, wantH: 720, wantOK: true},
		{name: "uppercase X", input: "1920X1080", wantW: 1920, wantH: 1080, wantOK: true},
		{name: "surrounding whitespace", input: "  1920x1080  ", wantW: 1920, wantH: 1080, wantOK: true},
		{name: "trailing junk rejected", input: "1920x1080garbage"},
		{name: "decimal rejected", input: "1920x1080.5"},
		{name: "zero rejected", input: "0x0"},
		{name: "negative rejected", input: "-1x-1"},
		{name: "overflow rejected", input: "99999x99999"},
		{name: "empty", input: ""},
		{name: "standard label rejected", input: "1080p"},
		{name: "single number rejected", input: "1920"},
		{name: "missing width", input: "x1080"},
		{name: "missing height", input: "1920x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, h, ok := parseWxHResolution(tt.input)
			if w != tt.wantW || h != tt.wantH || ok != tt.wantOK {
				t.Fatalf("parseWxHResolution(%q) = (%d, %d, %v), want (%d, %d, %v)",
					tt.input, w, h, ok, tt.wantW, tt.wantH, tt.wantOK)
			}
		})
	}

	dimensions := []struct {
		name  string
		input string
		wantW int
		wantH int
	}{
		{name: "WxH input", input: "1920x1080", wantW: 1920, wantH: 1080},
		{name: "label still works", input: "1080p", wantW: 1920, wantH: 1080},
	}
	for _, tt := range dimensions {
		t.Run("dimensions/"+tt.name, func(t *testing.T) {
			w, h := dimensionsFromResolutionV3(tt.input)
			if w != tt.wantW || h != tt.wantH {
				t.Fatalf("dimensionsFromResolutionV3(%q) = (%d, %d), want (%d, %d)",
					tt.input, w, h, tt.wantW, tt.wantH)
			}
		})
	}
}

// An HEVC level 6 tag allows a 4K picture 16 buffered pictures where level 5
// allows 6, so an exact hardware 5.1 decoder takes a 6.x-tagged source only
// when the picture buffer its SPS declares fits level 5.1 at its coded picture
// size (a 1080p picture may buffer 16) and the rest of the stream fits 5.1 too.
func TestVideoEligibleV3HEVCLevel6TagByDeclaredPictureBuffer(t *testing.T) {
	for _, tc := range []struct {
		name          string
		width, height int
		buffer        int
		want          bool
	}{
		{name: "4K declaring 5 pictures", width: 3840, height: 2160, buffer: 5, want: true},
		{name: "4K declaring 7 pictures", width: 3840, height: 2160, buffer: 7},
		{name: "4K with an unknown buffer", width: 3840, height: 2160},
		{name: "1080p declaring 12 pictures", width: 1920, height: 1080, buffer: 12, want: true},
		// 3840x1740 would buffer 8, but a coded picture up to 1792 high is
		// over three quarters of level 5.1's picture size, so 6.
		{name: "cropped 4K declaring 7 pictures", width: 3840, height: 1740, buffer: 7},
		// 3840x2320 fits level 5.1's picture size, but a coded picture up
		// to 2368 high does not.
		{name: "3840x2320 declaring 6 pictures", width: 3840, height: 2320, buffer: 6},
	} {
		source := SourceDescriptorV3{
			VideoCodec: "hevc", VideoProfile: "main 10", VideoLevel: 186, BitDepth: 10,
			Width: tc.width, Height: tc.height, FrameRate: 23.976, BitrateKbps: 31_800,
			videoMaxDecPicBuffering: tc.buffer,
		}
		req := validStartRequestV3()
		req.Capabilities.CodecsVideo = []string{"hevc"}
		req.Capabilities.CodecsVideoHardware = []string{"hevc"}
		req.Capabilities.VideoDecode = hevcMain10DecodeV3()
		// No dimension bounds, so the level's picture limits decide.
		req.Capabilities.VideoDecode[0].MaxWidth, req.Capabilities.VideoDecode[0].MaxHeight = 0, 0
		if eligible, _ := videoEligibleV3(source, req); eligible != tc.want {
			t.Errorf("%s: eligible = %v, want %v", tc.name, eligible, tc.want)
		}
	}
}
