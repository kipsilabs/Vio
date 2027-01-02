package nodecontrol

// ProxyConfig is the part of a proxy's configuration document only a proxy
// reads, beyond what the document's shared sections carry. The shared
// sections give a proxy its
// identity, drain request, log settings and, in playback, the FFmpeg path and
// transcode directory it extracts fonts, theme audio and subtitles with.
//
// Every field added after the first two is omitempty, so a proxy's revision
// only moves when one of them is set.
type ProxyConfig struct {
	// TrustedProxies is clientip.trusted_proxies as stored: the CIDRs of the
	// reverse proxies whose forwarded client address the proxy believes, or
	// "" for the built-in default (clientip.DefaultTrustedProxies).
	TrustedProxies string `json:"trusted_proxies"`
	// Download carries the prepared-download bandwidth caps a proxy enforces
	// while it serves downloads.
	Download ProxyDownloadConfig `json:"download"`
	// StreamTokenKeys is the public half of the core's Ed25519 stream token
	// keys, which a proxy that works from its own node key verifies stream
	// tokens with (streamtoken.NewProxyVerifier). Absent while the
	// deployment has no such keys.
	StreamTokenKeys *StreamTokenKeys `json:"stream_token_keys,omitempty"`
}

// ProxyDownloadConfig carries the download bandwidth caps, in bytes a second,
// as the configuration holds them (download.server_bandwidth_mbps and
// download.user_bandwidth_mbps converted); 0 is unlimited.
type ProxyDownloadConfig struct {
	ServerBandwidthBPS int64 `json:"server_bandwidth_bps"`
	UserBandwidthBPS   int64 `json:"user_bandwidth_bps"`
}
