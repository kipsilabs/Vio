package nodecontrol

import "net/http"

// HandleProxySync serves POST /api/internal/nodes/self/proxy/sync: the
// revocations a proxy reconciles its open responses and cached grants with.
func (s *Server) HandleProxySync(w http.ResponseWriter, r *http.Request) {
	id, ok := proxyCaller(w, r)
	if !ok {
		return
	}
	authority := s.opts.Proxy.Sync
	if authority == nil {
		proxyRouteNotServed(w)
		return
	}
	var req ProxySyncRequest
	if !decodeProxyRequest(w, r, &req) {
		return
	}
	if len(req.Sessions) > MaxProxySyncEntries || len(req.Transports) > MaxProxySyncEntries ||
		len(req.Logins) > MaxProxySyncEntries {
		http.Error(w, "too many entries", http.StatusRequestEntityTooLarge)
		return
	}
	answer, err := authority.SyncProxy(r.Context(), id, req)
	if err == nil && answer == nil {
		answer = &ProxySyncResponse{}
	}
	if err != nil {
		s.writeProxyAnswer(w, r, id, "sync", nil, err)
		return
	}
	s.writeProxyAnswer(w, r, id, "sync", answer, nil)
}
