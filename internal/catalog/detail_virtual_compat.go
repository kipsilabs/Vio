package catalog

import (
	"context"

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
