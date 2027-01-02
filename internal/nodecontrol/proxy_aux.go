package nodecontrol

import "net/http"

// Entries of the two routes in the worker protocol registry.

// HandleProxyArtifactMissing serves POST
// /api/internal/nodes/self/proxy/artifact-missing: a proxy's report that a
// download artifact is gone from its origin node.
func (s *Server) HandleProxyArtifactMissing(w http.ResponseWriter, r *http.Request) {
	id, ok := proxyCaller(w, r)
	if !ok {
		return
	}
	authority := s.opts.Proxy.Artifacts
	if authority == nil {
		proxyRouteNotServed(w)
		return
	}
	var req ArtifactMissingRequest
	if !decodeProxyRequest(w, r, &req) {
		return
	}
	if req.DownloadToken == "" {
		http.Error(w, "download_token is required", http.StatusBadRequest)
		return
	}
	s.writeProxyAnswer(w, r, id, "artifact-missing", nil, authority.ReportArtifactMissing(r.Context(), id, req))
}

// HandleProxyDownloadBudget serves POST
// /api/internal/nodes/self/proxy/download-budget: a lease of download bytes
// from the budgets every server shares.
func (s *Server) HandleProxyDownloadBudget(w http.ResponseWriter, r *http.Request) {
	id, ok := proxyCaller(w, r)
	if !ok {
		return
	}
	authority := s.opts.Proxy.Budget
	if authority == nil {
		proxyRouteNotServed(w)
		return
	}
	var req DownloadBudgetRequest
	if !decodeProxyRequest(w, r, &req) {
		return
	}
	if req.UserID < 0 || req.Bytes <= 0 {
		http.Error(w, "a user_id and a positive bytes are required", http.StatusBadRequest)
		return
	}
	lease, err := authority.LeaseDownloadBudget(r.Context(), id, req)
	if err != nil {
		s.writeProxyAnswer(w, r, id, "download-budget", nil, err)
		return
	}
	s.writeProxyAnswer(w, r, id, "download-budget", lease, nil)
}
