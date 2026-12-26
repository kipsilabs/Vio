package downloads

import (
	"context"

	"github.com/Silo-Server/silo-server/internal/models"
)

type fakeManifestSource struct {
	detail *catalog.ItemDetail
	err    error
}

func (f fakeManifestSource) GetItemDetail(context.Context, string, catalog.AccessFilter) (*catalog.ItemDetail, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.detail, nil
}

// mapManifestSource serves per-content-id details and counts lookups, so tests
// can assert both access-denial handling and the series lookup.
type mapManifestSource struct {
	details map[string]*catalog.ItemDetail
	calls   map[string]int
}

func (m *mapManifestSource) GetItemDetail(_ context.Context, contentID string, _ catalog.AccessFilter) (*catalog.ItemDetail, error) {
	m.calls[contentID]++
	if d, ok := m.details[contentID]; ok {
		return d, nil
	}
	return nil, catalog.ErrItemNotFound
}

type fakeSubtitleSource struct {
	downloaded []subtitles.DownloadedSubtitle
}

func (f fakeSubtitleSource) ListDownloadedSubtitles(context.Context, int) ([]subtitles.DownloadedSubtitle, error) {
	return f.downloaded, nil
}

func (f fakeSubtitleSource) GetSubtitleContent(context.Context, int) (*subtitles.DownloadedSubtitle, []byte, error) {
	return nil, nil, ErrAssetNotFound
}

type fakeFileResolver struct {
	file *models.MediaFile
}

func (f fakeFileResolver) GetByID(context.Context, int) (*models.MediaFile, error) {
	return f.file, nil
}
func (f fakeFileResolver) GetByContentID(context.Context, string) ([]*models.MediaFile, error) {
	return nil, nil
}
func (f fakeFileResolver) GetByEpisodeID(context.Context, string) ([]*models.MediaFile, error) {
	return nil, nil
}
func (f fakeFileResolver) ListByEpisodeIDs(context.Context, []string) (map[string][]*models.MediaFile, error) {
	return nil, nil
}
