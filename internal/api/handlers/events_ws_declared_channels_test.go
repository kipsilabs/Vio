package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	apimw "github.com/Silo-Server/silo-server/internal/api/middleware"
	"github.com/Silo-Server/silo-server/internal/auth"
	"github.com/Silo-Server/silo-server/internal/cache"
	evt "github.com/Silo-Server/silo-server/internal/events"
	"github.com/Silo-Server/silo-server/internal/notifications"
	"github.com/Silo-Server/silo-server/internal/taskmanager"
)

// eventsWSTestConn dials the events websocket against a handler authenticated
// as the given claims, and returns a frame reader. These tests go through the
// real socket rather than calling the handler directly because the behavior
// under test — what a connection is subscribed to before it has said anything,
// and whether it survives the grace period — only exists in the connection
// loop.
func eventsWSTestConn(t *testing.T, hub *evt.Hub, claims *auth.Claims, query string) (
	*websocket.Conn,
	func(wantType string) map[string]json.RawMessage,
) {
	t.Helper()
	return eventsWSTestConnWithHandler(t, &EventsHandler{hub: hub}, claims, query)
}

func eventsWSTestConnWithHandler(
	t *testing.T,
	handler *EventsHandler,
	claims *auth.Claims,
	query string,
) (*websocket.Conn, func(wantType string) map[string]json.RawMessage) {
	t.Helper()
	return eventsWSTestConnActing(t, handler, claims, query, actingAdminIs(true))
}

// actingAdminIs is an acting-admin decision that answers the same for every
// profile.
func actingAdminIs(acting bool) apimw.ActingAdminDecider {
	return func(context.Context, apimw.ActingAdminRequest) (bool, error) { return acting, nil }
}

// eventsWSTestConnActing dials the v1 socket as claims, with decide as the
// acting-admin decision for an admin account.
func eventsWSTestConnActing(
	t *testing.T,
	handler *EventsHandler,
	claims *auth.Claims,
	query string,
	decide apimw.ActingAdminDecider,
) (*websocket.Conn, func(wantType string) map[string]json.RawMessage) {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := apimw.SetClaims(r.Context(), claims)
		ctx = apimw.SetActingAdminDecider(ctx, decide)
		handler.HandleWebSocket(w, r.WithContext(ctx))
	}))
	t.Cleanup(server.Close)

	conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+query, nil)
	if err != nil {
		t.Fatalf("dialing events websocket: %v", err)
	}
	if resp != nil && resp.Body != nil {
		t.Cleanup(func() { _ = resp.Body.Close() })
	}
	t.Cleanup(func() { _ = conn.Close() })

	readFrame := func(wantType string) map[string]json.RawMessage {
		t.Helper()
		if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatalf("setting read deadline: %v", err)
		}
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("reading %s frame: %v", wantType, err)
		}
		var frame map[string]json.RawMessage
		if err := json.Unmarshal(data, &frame); err != nil {
			t.Fatalf("frame is not JSON: %v (%s)", err, data)
		}
		if string(frame["type"]) != `"`+wantType+`"` {
			t.Fatalf("frame type = %s, want %q (frame: %s)", frame["type"], wantType, data)
		}
		return frame
	}

	return conn, readFrame
}

// The socket must answer control frames while a declared channel's snapshot
// query is blocked, then deliver the snapshot and later events in order.
func TestEventsSocketV2DeclaredChannelsSurviveSlowSnapshot(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	releaseSnapshot := sync.OnceFunc(func() { close(release) })
	defer releaseSnapshot()

	hub := evt.NewHub("test", &cache.NoopEventBus{})
	handler := &EventsHandler{
		hub:   hub,
		tasks: blockedTaskLister{entered: entered, release: release},
	}
	conn, readFrame := eventsWSTestConnWithHandler(t, handler,
		&auth.Claims{UserID: 1, Role: "admin"}, "?channels=tasks")
	readFrame("hello")
	readFrame("subscribed")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("snapshot query did not start")
	}

	pong := make(chan struct{}, 1)
	conn.SetPongHandler(func(payload string) error {
		if payload == "snapshot-probe" {
			pong <- struct{}{}
		}
		return nil
	})
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	type snapshotResult struct {
		data []byte
		err  error
	}
	snapshot := make(chan snapshotResult, 1)
	go func() {
		_, data, err := conn.ReadMessage()
		snapshot <- snapshotResult{data: data, err: err}
	}()
	if err := conn.WriteControl(websocket.PingMessage, []byte("snapshot-probe"), time.Now().Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pong:
	case result := <-snapshot:
		t.Fatalf("socket ended before answering ping while snapshot was blocked: %v", result.err)
	case <-time.After(5 * time.Second):
		t.Fatal("socket reader did not answer ping while snapshot was blocked")
	}
	releaseSnapshot()
	result := <-snapshot
	if result.err != nil {
		t.Fatalf("reading released snapshot: %v", result.err)
	}
	var frame map[string]json.RawMessage
	if err := json.Unmarshal(result.data, &frame); err != nil {
		t.Fatal(err)
	}
	if string(frame["type"]) != `"snapshot"` || string(frame["channel"]) != `"tasks"` {
		t.Fatalf("snapshot frame = %s", result.data)
	}

	if err := hub.PublishJSON(context.Background(), evt.ChannelTasks, "tasks.changed",
		map[string]string{"id": "t1"}, evt.PublishOptions{}); err != nil {
		t.Fatalf("publishing: %v", err)
	}
	if event := readFrame("event"); string(event["channel"]) != `"tasks"` {
		t.Errorf("event channel = %s, want tasks", event["channel"])
	}
}

// blockedTaskLister keeps snapshot work pending until the test observes the
// socket reader answering a ping.
type blockedTaskLister struct {
	entered chan struct{}
	release <-chan struct{}
}

func (s blockedTaskLister) ListTasks(bool) []taskmanager.TaskInfo {
	close(s.entered)
	<-s.release
	return []taskmanager.TaskInfo{}
}

func TestResolveChannelSelectionDeniesByDefault(t *testing.T) {
	allowed := allowedChannelsForRole("user")

	subs, accepted, rejected := resolveChannelSelection(
		[]evt.EventChannel{evt.ChannelSessions, "bogus", evt.ChannelNotifications},
		allowed,
		"", // unbound: notifications requires a profile-bound ticket
	)

	if len(subs) != 0 || len(accepted) != 0 {
		t.Fatalf("nothing should have been accepted: subs=%v accepted=%v", subs, accepted)
	}
	codes := make(map[string]evt.EventChannel, len(rejected))
	for _, r := range rejected {
		codes[r.Code] = r.Channel
	}
	if codes["forbidden"] != evt.ChannelSessions {
		t.Errorf("sessions not rejected as forbidden: %v", rejected)
	}
	if codes["unknown_channel"] != "bogus" {
		t.Errorf("bogus not rejected as unknown: %v", rejected)
	}
	if codes["profile_required"] != evt.ChannelNotifications {
		t.Errorf("notifications not rejected as profile_required: %v", rejected)
	}
}

// TestResolveChannelSelectionBoundsTheAnswer is the amplification guard.
// Refusals quote the name they refuse, so once an unknown channel stopped
// closing the connection, the response grew with the request: a large selection
// of distinct garbage names produced a far larger subscribed frame, buffered
// server-side. The answer has to be bounded independently of the request.
func TestResolveChannelSelectionBoundsTheAnswer(t *testing.T) {
	requested := make([]evt.EventChannel, 0, 5000)
	for i := range 5000 {
		requested = append(requested, evt.EventChannel("bogus-"+strconv.Itoa(i)))
	}

	subs, accepted, rejected := resolveChannelSelection(requested, allowedChannelsForRole("user"), "")

	if len(subs) != 0 || len(accepted) != 0 {
		t.Fatalf("garbage names were accepted: subs=%v accepted=%v", subs, accepted)
	}
	// Every considered name is refused, plus exactly one entry for the overrun.
	if len(rejected) != maxRequestedChannels+1 {
		t.Fatalf("rejected %d entries, want %d", len(rejected), maxRequestedChannels+1)
	}
	overrun := rejected[len(rejected)-1]
	if overrun.Code != "too_many_channels" {
		t.Errorf("last rejection code = %q, want too_many_channels", overrun.Code)
	}

	// The response must not scale with the request, whatever the constants are.
	encoded, err := json.Marshal(evt.EventsSubscribedMessage{
		Type:     "subscribed",
		Channels: accepted,
		Rejected: rejected,
	})
	if err != nil {
		t.Fatalf("encoding subscribed frame: %v", err)
	}
	if len(encoded) > 8*1024 {
		t.Errorf("subscribed frame is %d bytes for a garbage selection", len(encoded))
	}
}

// TestResolveChannelSelectionRefusesPluginsChannel pins that the host-to-plugin
// dispatch channel is not reachable from a client connection, for any role.
func TestResolveChannelSelectionRefusesPluginsChannel(t *testing.T) {
	for _, role := range []string{"user", "admin"} {
		t.Run(role, func(t *testing.T) {
			subs, accepted, rejected := resolveChannelSelection(
				[]evt.EventChannel{evt.ChannelPlugins}, allowedChannelsForRole(role), "profile-1")

			if len(subs) != 0 || len(accepted) != 0 {
				t.Fatalf("%s was granted the plugins channel: %v", role, accepted)
			}
			if len(rejected) != 1 || rejected[0].Code != "unknown_channel" {
				t.Errorf("rejected = %v, want a single unknown_channel entry", rejected)
			}
		})
	}
}
