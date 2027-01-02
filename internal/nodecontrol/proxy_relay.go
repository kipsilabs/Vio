package nodecontrol

import (
	"errors"
	"net/http"
)

// HandleProxyRelayPermit serves POST
// /api/internal/nodes/self/proxy/relay-permits: a credential for one relay
// to a transcode node.
func (s *Server) HandleProxyRelayPermit(w http.ResponseWriter, r *http.Request) {
	id, ok := proxyCaller(w, r)
	if !ok {
		return
	}
	authority := s.opts.Proxy.Relays
	if authority == nil {
		proxyRouteNotServed(w)
		return
	}
	var req RelayPermitRequest
	if !decodeProxyRequest(w, r, &req) {
		return
	}
	switch {
	case (req.TransportID == "") == (req.ArtifactID == ""):
		http.Error(w, "exactly one of transport_id and artifact_id is required", http.StatusBadRequest)
		return
	case req.StreamToken == "" && req.RelayProof == "":
		http.Error(w, "stream_token or relay_proof is required", http.StatusBadRequest)
		return
	case len(req.FailedNodes) > MaxRelayFailedNodes:
		http.Error(w, "too many failed_nodes", http.StatusBadRequest)
		return
	}
	permit, err := authority.RelayPermit(r.Context(), id, req)
	if err == nil && permit == nil {
		err = errors.New("relay-permits: no permit")
	}
	if err != nil {
		s.writeProxyAnswer(w, r, id, "relay-permits", nil, err)
		return
	}
	s.writeProxyAnswer(w, r, id, "relay-permits", permit, nil)
}
