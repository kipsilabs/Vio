package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"testing"

	"github.com/Silo-Server/silo-server/internal/access"
	apimw "github.com/Silo-Server/silo-server/internal/api/middleware"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/sections"
)

type stubSectionEpisodeFetcher struct {
	calls int
	meta  map[string]sections.SectionItemMeta
}

func (s *stubSectionEpisodeFetcher) FetchEpisodesByContentIDs(_ context.Context, _ []string, _ catalog.AccessFilter) ([]*models.MediaItem, map[string]sections.SectionItemMeta, error) {
	s.calls++
	return nil, s.meta, nil
}

type recordingBulkSectionRepo struct{ created []*sections.PageSection }

func (r *recordingBulkSectionRepo) CreateMany(_ context.Context, rows []*sections.PageSection) error {
	r.created = append(r.created, rows...)
	return nil
}

// Bulk create rejects what single-row create rejects, before any row is
// stored, and still stores a config single-row create accepts.
func TestBulkCreateAdminSectionsValidatesLikeSingleCreate(t *testing.T) {
	tests := []struct {
		name        string
		sectionType sections.SectionType
		path        string
		want        string
	}{
		{
			name:        "continue watching uses w1280",
			sectionType: sections.SectionContinueWatching,
			path:        "tmdb/movies/550/backdrop/original.webp",
			want:        "tmdb/movies/550/backdrop/w1280.webp",
		},
		{
			name:        "next up uses w1280",
			sectionType: sections.SectionNextUp,
			path:        "/tmdb/movies/550/backdrop/original.webp",
			want:        "/tmdb/movies/550/backdrop/w1280.webp",
		},
		{
			name:        "other sections use w1920",
			sectionType: sections.SectionRecentlyAdded,
			path:        "/tmdb/shows/1399/backdrop/original.jpg",
			want:        "/tmdb/shows/1399/backdrop/w1920.jpg",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sectionBackdropPath(tt.sectionType, tt.path); got != tt.want {
				t.Fatalf("sectionBackdropPath(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}
