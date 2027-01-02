// Package nodecontrol owns the transcode node control plane: the
// /api/internal/nodes/ routes a transcode node calls with its own key, the
// authentication in front of them on the core, and the node's client for them
// (configuration, reports, logs, health changes, and resolving the recipe and
// playback identity of a transport it serves).
package nodecontrol

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/Silo-Server/silo-server/internal/logthrottle"
	"github.com/Silo-Server/silo-server/internal/nodeauth"
	"github.com/Silo-Server/silo-server/internal/nodepool"
)

// KeySource returns the key of a transcode node by id, whether or not the
// node is enabled, and an error for a deleted, keyless, or non-transcode
// node. *nodepool.KeyRegistry implements it.
type KeySource = nodeauth.NodeKeys

type nodeIDContextKey struct{}

// RequireNode authenticates a request signed by a transcode node with its own
// key (nodeauth.VerifyFromNode) and puts the verified node id in the request
// context, where NodeID reads it. A disabled node is accepted, because it
// keeps serving the streams it already has; a deleted node, a node without a
// key, a proxy, and anything unsigned or badly signed get a plain-text 401.
// A request refused because the node it names has no key is logged with the
// node and the reason, at most once a minute per node. Handlers take the
// node's identity from NodeID, never from a body.
func RequireNode(keys KeySource) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nodeID, err := nodeauth.VerifyFromNode(r, keys)
			if err != nil {
				warnNoNodeKey(r, err)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), nodeIDContextKey{}, nodeID)))
		})
	}
}

// noKeyLog spaces the warnings about one node's keyless requests: a deleted
// or keyless node that is still running calls every second.
var noKeyLog = logthrottle.New[int](time.Minute)

// warnNoNodeKey logs a request refused because the node it names has no key
// on this server, which otherwise answers only a bare 401.
func warnNoNodeKey(r *http.Request, err error) {
	keyErr, ok := errors.AsType[*nodeauth.NodeKeyError](err)
	if !ok || !noKeyLog.Allow(keyErr.NodeID) {
		return
	}
	slog.WarnContext(r.Context(), "refused a transcode node's request: this server has no key for the node it names",
		"component", "nodecontrol", "node_id", keyErr.NodeID, "reason", noKeyReason(keyErr.Err),
		"remote_addr", r.RemoteAddr)
}

// noKeyReason names why a node has no key, from the key source's error.
func noKeyReason(err error) string {
	switch {
	case errors.Is(err, nodepool.ErrNodeNotFound):
		return "unknown or deleted node"
	case errors.Is(err, nodepool.ErrNodeKeyNotIssuable):
		return "not a transcode node"
	case errors.Is(err, nodeauth.ErrNoNodeKey):
		return "no key issued, or its stored key cannot be decrypted"
	default:
		return "key lookup failed: " + err.Error()
	}
}

// NodeID returns the id of the transcode node RequireNode authenticated for
// this request, and false outside a RequireNode chain.
// RequireNodeType admits only a node whose row has type nodeType
// (nodepool.NodeTypeTranscode or nodepool.NodeTypeProxy), so a proxy's key
// cannot call the routes that hand a transcode node its recipes and sources,
// and a transcode node's key cannot call a proxy's routes. It runs behind
// RequireNode and reads the type from nodes, by the id RequireNode verified:
// the type comes from the node's row, never from the request. A node of the
// other type gets a plain-text 403, logged at most once a minute per node,
// and a node nodes does not hold (deleted since its key was checked) the 401
// RequireNode would give its next request.
func RequireNodeType(nodes IdentitySource, nodeType string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, ok := NodeID(r.Context())
			if !ok || nodes == nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			node, known := nodes.Identity(id)
			if !known {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if node.Type != nodeType {
				if wrongTypeLog.Allow(id) {
					slog.WarnContext(r.Context(), "refused a node's request to a route that is not for its type",
						"component", "nodecontrol", "node_id", id, "node_type", node.Type, "route_type", nodeType,
						"path", r.URL.Path, "remote_addr", r.RemoteAddr)
				}
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// wrongTypeLog spaces the warnings about one node calling the other type's
// routes.
var wrongTypeLog = logthrottle.New[int](time.Minute)

func NodeID(ctx context.Context) (int, bool) {
	id, ok := ctx.Value(nodeIDContextKey{}).(int)
	return id, ok && id > 0
}
