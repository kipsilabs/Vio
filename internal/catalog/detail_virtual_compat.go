package catalog

import (
	"context"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

type VirtualCandidateScoreSource func(ctx context.Context, contentID string, files []*models.MediaFile) map[int]VirtualCandidateScore

type VersionSourceMismatchSource func(*models.MediaFile) *VersionSourceMismatch

func versionInventoryPrepared(v FileVersion) bool {
	return !v.Failed && v.ProbedAt != nil && !v.ProbedAt.IsZero() && (v.Available == nil || *v.Available)
}

func partitionPreparedVersions(versions []FileVersion) []FileVersion {
	if len(versions) < 2 {
		return versions
	}
	prepared := make([]FileVersion, 0, len(versions))
	other := make([]FileVersion, 0, len(versions))
	for _, v := range versions {
		if versionInventoryPrepared(v) {
			prepared = append(prepared, v)
		} else {
			other = append(other, v)
		}
	}
	if len(prepared) == 0 || len(other) == 0 {
		return versions
	}
	return append(prepared, other...)
}

func (s *DetailService) SetVirtualRankingSource(source VirtualRankingSource) {
	s.virtualRankingSource = source
}

func (s *DetailService) SetVirtualCandidateScoreSource(source VirtualCandidateScoreSource) {
	s.virtualScoreSource = source
}

func (s *DetailService) attachVirtualRanking(ctx context.Context, contentID string, detail *WatchDetail, files []*models.MediaFile) {
	if s.virtualRankingSource == nil || detail == nil || len(detail.Versions) == 0 {
		return
	}
	rankings := s.virtualRankingSource(ctx, contentID, files)
	if len(rankings) == 0 {
		return
	}
	if ranking, ok := virtualRankingForVersions(rankings, detail.Versions); ok {
		detail.VirtualRanking = ranking
	}
	for i := range detail.PlaybackVariants {
		for p := range detail.PlaybackVariants[i].Parts {
			ranking, ok := virtualRankingForVersions(rankings, detail.PlaybackVariants[i].Parts[p].Versions)
			if !ok {
				continue
			}
			detail.PlaybackVariants[i].VirtualRanking = ranking
			break
		}
	}
}

func virtualRankingForVersions(rankings map[int]VirtualRanking, versions []FileVersion) (*VirtualRanking, bool) {
	for i := range versions {
		if ranking, ok := rankings[versions[i].FileID]; ok {
			out := ranking
			return &out, true
		}
	}
	return nil, false
}

func (s *DetailService) SetVersionSourceMismatchSource(source VersionSourceMismatchSource) {
	s.versionSourceMismatch = source
}

func (s *DetailService) versionSourceMismatchFor(file *models.MediaFile) *VersionSourceMismatch {
	if s == nil || s.versionSourceMismatch == nil || file == nil {
		return nil
	}
	return s.versionSourceMismatch(file)
}

type VirtualCandidateScore struct {
	ProviderOrder  *int
	Score          int
	MatchedFormats []string
}

var virtualScoreTimeout = 1500 * time.Millisecond

const virtualScoreConcurrency = 8

func (s *DetailService) attachVirtualCandidateScores(ctx context.Context, contentID string, versions []FileVersion, files []*models.MediaFile) {
	if s.virtualScoreSource == nil || len(versions) == 0 {
		return
	}
	applyVirtualCandidateScores(versions, s.scoreVirtualCandidates(ctx, contentID, files))
}

func applyVirtualCandidateScores(versions []FileVersion, scores map[int]VirtualCandidateScore) {
	for i := range versions {
		score, ok := scores[versions[i].FileID]
		if !ok {
			continue
		}
		if score.Score != 0 {
			v := score.Score
			versions[i].FormatScore = &v
		}
		versions[i].MatchedFormats = score.MatchedFormats
		versions[i].providerOrder = score.ProviderOrder
	}
}

func (s *DetailService) scoreVirtualCandidates(ctx context.Context, contentID string, files []*models.MediaFile) map[int]VirtualCandidateScore {
	scoreCtx, cancel := context.WithTimeout(ctx, virtualScoreTimeout)
	defer cancel()
	s.virtualScoreSemOnce.Do(func() {
		s.virtualScoreSem = make(chan struct{}, virtualScoreConcurrency)
	})
	select {
	case s.virtualScoreSem <- struct{}{}:
	case <-scoreCtx.Done():
		return nil
	}
	done := make(chan map[int]VirtualCandidateScore, 1)
	go func() {
		defer func() { <-s.virtualScoreSem }()
		defer func() {
			if recover() != nil {
				done <- nil
			}
		}()
		done <- s.virtualScoreSource(scoreCtx, contentID, files)
	}()
	select {
	case scores := <-done:
		return scores
	case <-scoreCtx.Done():
		return nil
	}
}
