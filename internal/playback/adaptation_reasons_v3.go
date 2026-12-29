package playback

// Adaptation-reason derivation for planner results: ported from upstream
// candidate planner logic; vocabulary lives in adaptation_reasons_vocab.go.

func (p *candidatePlannerV3) qualityAdaptationReasonV3(quality QualityResultV3) string {
	switch quality.Reason {
	case qualityReasonDeviceLimitV3:
		return AdaptationResolutionLimit
	case qualityReasonBandwidthLimitV3:
		// A buffering_quality_v1 client marks a measured estimate `probe`. One it
		// sends without a source was stepped down after a stall that showed no
		// slow link, or repeats an earlier step-down.
		request := p.input.Request
		if request.BandwidthEstimateSource == BandwidthEstimateObservedRebufferV3 ||
			(request.BandwidthEstimateSource == "" && HasFeatureV3(request.ClientFeatures, FeatureBufferingQualityV1)) {
			return AdaptationBuffering
		}
		return AdaptationBandwidthLimit
	case decisionReasonBandwidthCapV3:
		return p.capAdaptationReasonV3()
	case qualityReasonFixedRungV3:
		return AdaptationQualitySelected
	}
	return ""
}

// capAdaptationReasonV3 names whose bitrate cap binds: the server's stream
// limit when it is the lower one, else the request's.
func (p *candidatePlannerV3) capAdaptationReasonV3() string {
	if p.serverCapBinds {
		return AdaptationServerBitrateLimit
	}
	return AdaptationBandwidthCap
}

// videoAdaptationReasonsV3 explains a video file's selected route; direct
// play has no reasons.
func (p *candidatePlannerV3) videoAdaptationReasonsV3(result PlannerResultV3) []string {
	if result.Plan == nil {
		return nil
	}
	f, request, source := &p.video, p.input.Request, p.source
	reasons := adaptationReasonsV3{}
	switch result.PlayMethod {
	case PlayTranscode:
		reasons.add(AdaptationVideoCodecUnsupported, !f.videoOK && !f.evidenceInsufficient)
		reasons.add(AdaptationVideoCapabilityUnconfirmed, !f.videoOK && f.evidenceInsufficient)
		reasons.add(AdaptationDynamicRangeUnsupported, !f.anyCopyRange())
		if f.quality.RequiresTranscode {
			quality := p.qualityAdaptationReasonV3(f.quality)
			reasons.add(quality, quality != "")
			reasons.add(p.capAdaptationReasonV3(), p.capRequiresEncode)
		}
		reasons.add(AdaptationSubtitleBurnIn, result.SubtitleBurnIn)
		if f.transcodeReason == transcodeReasonCopyExhaustedV3 {
			// The video could be copied, but no copy route is left: either
			// they failed on the device, or none was open for this source.
			reasons.add(AdaptationDirectPlayFailed, len(p.input.AttemptedKeys) > 0)
			p.originalBlockersV3(reasons)
		}
		// An audio-converting remux may not fit the server's cap, so the
		// encode follows (transcodeStageFacts). The cap is the reason only
		// when it rejected that remux; one that fitted and then failed on the
		// device is a failed copy.
		if len(reasons) == 0 && p.input.ServerBitrateCapKbps > 0 && f.remuxActive &&
			(f.remuxAudio.progressiveConverts || f.remuxAudio.hlsConverts) {
			capRejected := p.capRejectsAudioRemuxV3()
			reasons.add(AdaptationServerBitrateLimit, capRejected)
			reasons.add(AdaptationDirectPlayFailed, !capRejected && len(p.input.AttemptedKeys) > 0)
		}
		// The encode always re-encodes audio; name the audio only when the
		// audio alone could not have been copied.
		reasons.add(AdaptationAudioCodecUnsupported, !f.audioOK)
		reasons.add(AdaptationAudioChannelsUnsupported, f.audioOK && !f.noAudioTrack &&
			deliveryExceedsMaxChannelsV3(request, DeliveryClassHLSV3, source.AudioCodec, source.AudioChannels))
	case PlayRemux:
		a := &f.remuxAudio
		if result.TranscodeAudio {
			hls := result.Plan.Delivery == DeliveryRemuxHLSV3
			codecConverts, channelLimited := a.progressiveCodecConverts, a.progressiveChannelLimited
			if hls {
				codecConverts, channelLimited = a.hlsCodecConverts, a.hlsChannelLimited
			}
			reasons.add(AdaptationAudioCodecUnsupported, !f.audioOK || codecConverts && a.firefoxAAC == nil)
			reasons.add(AdaptationAudioChannelsUnsupported, channelLimited)
			reasons.add(AdaptationDeviceWorkaround, a.firefoxAAC != nil || hls && a.hlsQuirkConverts)
		}
		reasons.add(AdaptationDynamicRangeUnsupported, !f.originalRangeOK())
		p.originalBlockersV3(reasons)
		p.attemptedOriginalV3(reasons)
	}
	return reasons.list()
}

// attemptedOriginalV3 names a failed direct play as the reason for a remux
// nothing else forced: the original route was open, so the planner passed it
// over only because the client had already tried it.
func (p *candidatePlannerV3) attemptedOriginalV3(reasons adaptationReasonsV3) {
	reasons.add(AdaptationDirectPlayFailed, len(reasons) == 0 && len(p.input.AttemptedKeys) > 0)
}

// capRejectsAudioRemuxV3 reports whether the server's bitrate cap left out an
// audio-converting copy remux, as progressiveCandidate and hlsRemuxCandidate
// check it.
func (p *candidatePlannerV3) capRejectsAudioRemuxV3() bool {
	a := &p.video.remuxAudio
	return a.progressiveConverts && !audioRemuxFitsServerCapV3(p.input, p.file, a.progressiveAACChannels) ||
		a.hlsConverts && !audioRemuxFitsServerCapV3(p.input, p.file, a.hlsAACChannels)
}

// originalBlockersV3 adds what kept a copyable video from the original route.
func (p *candidatePlannerV3) originalBlockersV3(reasons adaptationReasonsV3) {
	f, request := &p.video, p.input.Request
	reasons.add(AdaptationAudioChannelsUnsupported, !f.noAudioTrack &&
		deliveryExceedsMaxChannelsV3(request, DeliveryClassOriginalHTTPV3, p.source.AudioCodec, p.source.AudioChannels))
	reasons.add(AdaptationAudioTrackSelection, !f.originalAudioOK)
	reasons.add(AdaptationSubtitleUnsupported, !f.originalSubtitleOK)
	reasons.add(AdaptationContainerUnsupported, !containsFoldV3(request.Capabilities.Containers, p.source.Container) ||
		!deliveryAvailableV3(request, DeliveryClassOriginalHTTPV3))
}

// audioOnlyAdaptationReasonsV3 explains an audio-only file's selected route.
func (p *candidatePlannerV3) audioOnlyAdaptationReasonsV3(result PlannerResultV3, audioOK, capExceeded bool) []string {
	if result.Plan == nil || result.PlayMethod != PlayRemux {
		return nil
	}
	request, source := p.input.Request, p.source
	reasons := adaptationReasonsV3{}
	if result.TranscodeAudio {
		reasons.add(p.capAdaptationReasonV3(), capExceeded)
		// A convert neither the codec nor the cap forced is one the
		// progressive delivery needs: for its channel ceiling, or its codecs.
		channelLimited := deliveryExceedsMaxChannelsV3(request, DeliveryClassProgressiveV3, source.AudioCodec, source.AudioChannels)
		reasons.add(AdaptationAudioCodecUnsupported, !audioOK || !capExceeded && !channelLimited)
		reasons.add(AdaptationAudioChannelsUnsupported, audioOK && !capExceeded && channelLimited)
	}
	// The original delivery's own channel ceiling can rule it out while the
	// remux copies the audio.
	reasons.add(AdaptationAudioChannelsUnsupported, deliveryExceedsMaxChannelsV3(request, DeliveryClassOriginalHTTPV3, source.AudioCodec, source.AudioChannels))
	reasons.add(AdaptationAudioTrackSelection, !originalPlaysAudioV3(p.file, p.source, p.input.AudioTrackIndex, request))
	reasons.add(AdaptationContainerUnsupported, !containsFoldV3(request.Capabilities.Containers, source.Container) ||
		!deliveryAvailableV3(request, DeliveryClassOriginalHTTPV3))
	p.attemptedOriginalV3(reasons)
	return reasons.list()
}
