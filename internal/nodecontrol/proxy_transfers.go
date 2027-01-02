package nodecontrol

import "net/http"

// HandleProxyDownloadTransfers serves POST
// /api/internal/nodes/self/proxy/download-transfers.
func (s *Server) HandleProxyDownloadTransfers(w http.ResponseWriter, r *http.Request) {
	id, ok := proxyCaller(w, r)
	if !ok {
		return
	}
	authority := s.opts.Proxy.Transfers
	if authority == nil {
		proxyRouteNotServed(w)
		return
	}
	var req DownloadTransferRequest
	if !decodeProxyRequest(w, r, &req) {
		return
	}
	if (req.DownloadToken == "") == (req.TransferID == "") || (req.End != nil && req.TransferID == "") {
		http.Error(w, "a download_token or a transfer_id is required", http.StatusBadRequest)
		return
	}
	answer, err := authority.HoldDownloadTransfer(r.Context(), id, req)
	if err != nil {
		s.writeProxyAnswer(w, r, id, "download-transfers", nil, err)
		return
	}
	s.writeProxyAnswer(w, r, id, "download-transfers", answer, nil)
}
