package requests

import (
	"context"
	"encoding/json"
)

type fakeTVDBResolver struct {
	tvdbID    int
	err       error
	gotTMDBID int
	gotIMDbID string
	calls     int
}

func (f *fakeTVDBResolver) ResolveSeriesTVDBID(_ context.Context, tmdbID int, imdbID string) (int, error) {
	f.calls++
	f.gotTMDBID = tmdbID
	f.gotIMDbID = imdbID
	return f.tvdbID, f.err
}

func (f *fakeStore) FillRequestDisplay(_ context.Context, id string, year *int, overview, posterPath, backdropPath string) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(id)
	if req == nil {
		return nil, ErrNotFound
	}
	if req.Year == nil && year != nil && *year > 0 {
		v := *year
		req.Year = &v
	}
	if req.Overview == "" {
		req.Overview = overview
	}
	if req.PosterPath == "" {
		req.PosterPath = posterPath
	}
	if req.BackdropPath == "" {
		req.BackdropPath = backdropPath
	}
	copy := *req
	return &copy, nil
}

func (f *fakeStore) SetRoutingFacts(_ context.Context, id string, facts RoutingFacts, details []SeasonDetail) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(id)
	if req == nil {
		return nil, ErrNotFound
	}
	if req.RoutingFacts.Captured() {
		out := *req
		return &out, nil
	}
	if f.factsSet == nil {
		f.factsSet = map[string]RoutingFacts{}
	}
	f.factsSet[id] = facts
	req.RoutingFacts = facts
	req.IsAnime = facts.Anime
	if len(req.SeasonDetails) == 0 && len(details) > 0 {
		req.SeasonDetails = details
	}
	copy := *req
	return &copy, nil
}

func (f *fakeStore) UpdateRoutingFacts(_ context.Context, id string, facts RoutingFacts) (*Request, error) {
	return f.mergeRoutingFacts(id, facts, false)
}

func (f *fakeStore) FillRoutingFacts(_ context.Context, id string, facts RoutingFacts) (*Request, error) {
	return f.mergeRoutingFacts(id, facts, true)
}

func (f *fakeStore) mergeRoutingFacts(id string, facts RoutingFacts, keepStored bool) (*Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := f.lookupLocked(id)
	if req == nil {
		return nil, ErrNotFound
	}
	stored, patch := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	for target, from := range map[*map[string]json.RawMessage]RoutingFacts{&stored: req.RoutingFacts, &patch: facts} {
		raw, err := json.Marshal(from)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, target); err != nil {
			return nil, err
		}
	}
	for key, value := range patch {
		if _, held := stored[key]; !held || !keepStored {
			stored[key] = value
		}
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return nil, err
	}
	var merged RoutingFacts
	if err := json.Unmarshal(raw, &merged); err != nil {
		return nil, err
	}
	req.RoutingFacts = merged
	out := *req
	return &out, nil
}
