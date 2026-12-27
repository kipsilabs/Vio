package jellycompat

import (
	"net/http/httptest"
	"testing"
)

func TestAsksToExcludeFavorites(t *testing.T) {
	tests := []struct {
		target string
		want   bool
	}{
		{"/Items?IsFavorite=false", true},
		{"/Items?isfavorite=False", true},
		{"/Items?IsFavorite=false&Filters=IsFavorite", false},
		{"/Items?IsFavorite=true", false},
		{"/Items", false},
	}
	for _, tt := range tests {
		r := httptest.NewRequest("GET", tt.target, nil)
		if got := asksToExcludeFavorites(r); got != tt.want {
			t.Errorf("asksToExcludeFavorites(%q) = %t, want %t", tt.target, got, tt.want)
		}
	}
}

func TestItemsQueryCanExcludeFavorites(t *testing.T) {
	played := true
	unplayed := false
	tests := []struct {
		name  string
		query itemsQuery
		want  bool
	}{
		{"movie browse", itemsQuery{hasItemTypeFilter: true}, true},
		{"typed resume list", itemsQuery{isResumable: true, hasItemTypeFilter: true}, false},
		{"collection", itemsQuery{parentCollectionID: "collection-1", hasItemTypeFilter: true}, false},
		{"untyped search", itemsQuery{searchTerm: "film"}, false},
		{"untyped played list", itemsQuery{isPlayed: &played}, false},
		{"untyped unplayed list", itemsQuery{isPlayed: &unplayed}, true},
	}
	for _, tt := range tests {
		if got := tt.query.canExcludeFavorites(); got != tt.want {
			t.Errorf("%s: canExcludeFavorites() = %t, want %t", tt.name, got, tt.want)
		}
	}
}
