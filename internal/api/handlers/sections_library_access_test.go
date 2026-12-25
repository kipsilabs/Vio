package handlers

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/Silo-Server/silo-server/internal/access"
	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/sections"
)

func TestProfileSectionSettingsRejectInaccessibleLibrary(t *testing.T) {
	for name, scope := range map[string]access.Scope{
		"outside allowlist": {AllowedLibraryIDs: []int{2}},
		"empty allowlist":   {AllowedLibraryIDs: []int{}},
		"disabled":          {DisabledLibraryIDs: []int{1}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := access.SetScope(t.Context(), scope)
			// No repositories are wired: rejection must precede any read or write.
			h := &SectionHandler{}
			q := SectionOverridesQuery{UserID: 1, ProfileID: "p1", Scope: "library", LibraryID: "1"}
			_, listErr := h.ListProfileOverrides(ctx, q)
			saveErr := h.SaveProfileOverrides(ctx, q, nil)
			resetErr := h.ResetProfileOverrides(ctx, q)
			_, resolveErr := h.ResolveProfileSectionSettings(ctx, 1, "p1", "library", new(1), catalog.AccessFilter{})
			for operation, err := range map[string]error{"list": listErr, "replace": saveErr, "reset": resetErr, "resolve": resolveErr} {
				apiErr, ok := errors.AsType[*APIError](err)
				if !ok || apiErr.Status != 404 {
					t.Errorf("%s error=%v, want 404", operation, err)
				}
			}
		})
	}
}

// TestAccessFilterKeepsAHeroTheViewerSees pins the hero banner after the
// access filter: when the page's hero is a row of a library the viewer
// cannot see, the next featured row they do see takes the banner.
func TestAccessFilterKeepsAHeroTheViewerSees(t *testing.T) {
	admin := []*sections.PageSection{
		{ID: "private", Position: 0, SectionType: sections.SectionRecentlyAdded, Featured: true, Enabled: true, Config: json.RawMessage(`{"filter_library_ids":[7]}`)},
		{ID: "shared", Position: 1, SectionType: sections.SectionRecentlyAdded, Featured: true, Enabled: true},
		{ID: "later", Position: 2, SectionType: sections.SectionRecentlyAdded, Featured: true, Enabled: true},
	}
	visible := filterResolvedSectionsByAccess(sections.Resolve(admin, nil), catalog.AccessFilter{AllowedLibraryIDs: []int{1}})
	var heroes []string
	for _, s := range visible {
		if s.Featured {
			heroes = append(heroes, s.ID)
		}
	}
	if !slices.Equal(heroes, []string{"shared"}) {
		t.Fatalf("featured rows the viewer sees = %v, want [shared]", heroes)
	}
}

func overrideByID(rows []userstore.SectionOverride, id string) *userstore.SectionOverride {
	for i := range rows {
		if rows[i].ID == id {
			return &rows[i]
		}
	}
	return nil
}

// TestAccessFilterKeepsAHeroTheViewerSees pins the hero banner after the
// access filter: when the page's hero is a row of a library the viewer
// cannot see, the next featured row they do see takes the banner.
func TestAccessFilterKeepsAHeroTheViewerSees(t *testing.T) {
	admin := []*sections.PageSection{
		{ID: "private", Position: 0, SectionType: sections.SectionRecentlyAdded, Featured: true, Enabled: true, Config: json.RawMessage(`{"filter_library_ids":[7]}`)},
		{ID: "shared", Position: 1, SectionType: sections.SectionRecentlyAdded, Featured: true, Enabled: true},
		{ID: "later", Position: 2, SectionType: sections.SectionRecentlyAdded, Featured: true, Enabled: true},
	}
	visible := filterResolvedSectionsByAccess(sections.Resolve(admin, nil), catalog.AccessFilter{AllowedLibraryIDs: []int{1}})
	var heroes []string
	for _, s := range visible {
		if s.Featured {
			heroes = append(heroes, s.ID)
		}
	}
	if !slices.Equal(heroes, []string{"shared"}) {
		t.Fatalf("featured rows the viewer sees = %v, want [shared]", heroes)
	}
}
