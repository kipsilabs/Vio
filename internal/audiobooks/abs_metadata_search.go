package audiobooks

import (
	"context"
	"fmt"

	"github.com/Silo-Server/silo-server/internal/audiobooks/abs"
	"github.com/Silo-Server/silo-server/internal/metadata"
)

// ABSMetadataSearcher adapts Silo's metadata service to the ABS search
// dialog: the audiobook provider chain names the providers, and a search runs
// the chain and keeps the named provider's results.
type ABSMetadataSearcher struct {
	Service *metadata.MetadataService
}

// NewABSMetadataSearcher wraps the metadata service for the ABS search routes.
func NewABSMetadataSearcher(svc *metadata.MetadataService) *ABSMetadataSearcher {
	return &ABSMetadataSearcher{Service: svc}
}

// BookProviders lists the audiobook metadata providers, highest priority
// first.
func (m *ABSMetadataSearcher) BookProviders(ctx context.Context) ([]abs.MetadataProviderInfo, error) {
	options, err := m.Service.ProviderOptions(ctx, audiobookItemType)
	if err != nil {
		return nil, err
	}
	out := make([]abs.MetadataProviderInfo, 0, len(options))
	for _, option := range options {
		out = append(out, abs.MetadataProviderInfo{Slug: option.Slug, Name: option.Name})
	}
	return out, nil
}

// SearchBooks searches the audiobook chain and keeps the named provider's
// results, so a provider value the dialog sends stays the same provider.
func (m *ABSMetadataSearcher) SearchBooks(ctx context.Context, slug, title, author string) ([]abs.BookMatch, error) {
	results, err := m.Service.SearchProviders(ctx, metadata.SearchQuery{
		Title:       title,
		Author:      author,
		ContentType: audiobookItemType,
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("abs metadata search: %w", err)
	}
	out := make([]abs.BookMatch, 0, len(results))
	for _, result := range results {
		if result.Provider != slug {
			continue
		}
		out = append(out, abs.BookMatch{
			Title:         result.Name,
			PublishedYear: result.Year,
			Description:   result.Overview,
			Cover:         result.ImageURL,
			ISBN:          result.ProviderIDs["isbn"],
			ASIN:          firstNonEmpty(result.ProviderIDs["asin"], result.ProviderIDs["audible"]),
		})
	}
	return out, nil
}

// firstNonEmpty returns the first value that is not blank.
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
