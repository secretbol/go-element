package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const (
	me     = id.UserID("@me:hs")
	dmRoom = id.RoomID("!dm:hs")
	group  = id.RoomID("!group:hs")
	group2 = id.RoomID("!group2:hs")
	secret = id.RoomID("!secret:hs")
)

type fakeHS struct {
	mu   sync.Mutex
	sent []string // "<method> <path>"
	body []map[string]any
}

func (f *fakeHS) record(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, r.Method+" "+r.URL.Path)
	var b map[string]any
	_ = json.NewDecoder(r.Body).Decode(&b)
	f.body = append(f.body, b)
}

func (f *fakeHS) handler() http.Handler {
	type dn = map[string]any
	members := map[string]map[string]dn{
		string(dmRoom): {string(me): {"display_name": "Me"}, "@a.asadollahi:hs": {"display_name": "Ali"}},
		string(group):  {string(me): {}, "@x:hs": {}, "@y:hs": {}},
		string(group2): {string(me): {}, "@x:hs": {}, "@y:hs": {}},
	}
	names := map[string]string{string(group): "SRE Fast Response", string(group2): "SRE Fast Response Archive"}
	mux := http.NewServeMux()
	mux.HandleFunc("/_matrix/client/v3/joined_rooms", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"joined_rooms": []string{string(dmRoom), string(group), string(group2)}})
	})
	mux.HandleFunc("/_matrix/client/v3/rooms/{room}/joined_members", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"joined": members[r.PathValue("room")]})
	})
	mux.HandleFunc("/_matrix/client/v3/rooms/{room}/state/m.room.name/", func(w http.ResponseWriter, r *http.Request) {
		n, ok := names[r.PathValue("room")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errcode":"M_NOT_FOUND","error":"no name"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"name": n})
	})
	mux.HandleFunc("/_matrix/client/v3/rooms/{room}/state/m.room.canonical_alias/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errcode":"M_NOT_FOUND","error":"no alias"}`))
	})
	mux.HandleFunc("/_matrix/client/v3/rooms/{room}/messages", func(w http.ResponseWriter, _ *http.Request) {
		// newest first, as the spec's backward direction returns them
		_ = json.NewEncoder(w).Encode(map[string]any{"chunk": []map[string]any{
			{"event_id": "$3", "type": "m.room.encrypted", "sender": "@a.asadollahi:hs", "origin_server_ts": 3000,
				"content": map[string]any{"algorithm": "m.megolm.v1.aes-sha2", "ciphertext": "x", "session_id": "s", "sender_key": "k"}},
			{"event_id": "$2", "type": "m.room.message", "sender": "@a.asadollahi:hs", "origin_server_ts": 2000,
				"content": map[string]any{"msgtype": "m.text", "body": "second"}},
			{"event_id": "$1", "type": "m.room.message", "sender": string(me), "origin_server_ts": 1000,
				"content": map[string]any{"msgtype": "m.text", "body": "first"}},
		}})
	})
	mux.HandleFunc("/_matrix/client/v3/rooms/{room}/state", func(w http.ResponseWriter, r *http.Request) {
		state := []map[string]any{}
		if r.PathValue("room") == string(secret) {
			state = append(state, map[string]any{
				"type": "m.room.encryption", "state_key": "", "sender": "@x:hs", "event_id": "$e",
				"content": map[string]any{"algorithm": "m.megolm.v1.aes-sha2"},
			})
		}
		_ = json.NewEncoder(w).Encode(state)
	})
	mux.HandleFunc("/_matrix/client/v3/sync", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"next_batch": "s1", "rooms": map[string]any{"join": map[string]any{
			string(group): map[string]any{"unread_notifications": map[string]any{"notification_count": 4, "highlight_count": 0}},
		}}})
	})
	mux.HandleFunc("/_matrix/media/v3/upload", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.sent = append(f.sent, r.Method+" "+r.URL.Path)
		f.body = append(f.body, map[string]any{"content_type": r.Header.Get("Content-Type"), "filename": r.URL.Query().Get("filename")})
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"content_uri":"mxc://hs/file"}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		_, _ = w.Write([]byte(`{"event_id":"$sent"}`))
	})
	return mux
}

type failDec struct{}

func (failDec) Decrypt(context.Context, *event.Event) (*event.Event, error) {
	return nil, errors.New("no session")
}

func newTestClient(t *testing.T, dec decrypter) (*Client, *fakeHS) {
	t.Helper()
	f := &fakeHS{}
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	cli, err := mautrix.NewClient(srv.URL, me, "tok")
	if err != nil {
		t.Fatal(err)
	}
	return newClient(cli, dec), f
}

func TestRoomsNamesDMsAndUnreadOrder(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(t, nil)

	rooms, err := c.Rooms(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 3 || rooms[0].ID != group || rooms[0].Unread != 4 {
		t.Fatalf("unread room must come first: %+v", rooms)
	}
	for _, r := range rooms {
		if r.ID == dmRoom && (r.Name != "Ali" || r.DMWith != "@a.asadollahi:hs" || r.Members != 2) {
			t.Fatalf("DM room: %+v", r)
		}
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(t, nil)
	ctx := context.Background()

	for spec, want := range map[string]id.RoomID{
		"!raw:hs":           "!raw:hs",
		"a.asadollahi":      dmRoom,
		"@a.asadollahi:hs":  dmRoom,
		"sre fast response": group, // exact beats substring
		"archive":           group2,
	} {
		got, err := c.Resolve(ctx, spec)
		if err != nil || got != want {
			t.Errorf("Resolve(%q) = %q, %v; want %q", spec, got, err, want)
		}
	}
	if _, err := c.Resolve(ctx, "SRE"); err == nil || !strings.Contains(err.Error(), string(group2)) {
		t.Errorf("ambiguous name must list candidates, got %v", err)
	}
	if _, err := c.Resolve(ctx, "nothing-like-this"); err == nil {
		t.Error("unknown name must fail")
	}
}

func TestHistoryOrderAndUndecryptable(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(t, failDec{})

	msgs, err := c.History(context.Background(), dmRoom, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 || msgs[0].Body != "first" || msgs[1].Body != "second" {
		t.Fatalf("must be oldest first: %+v", msgs)
	}
	if !msgs[2].Encrypted || !msgs[2].Undecryptable || !strings.Contains(msgs[2].Body, "no session") {
		t.Fatalf("encrypted event the device cannot read: %+v", msgs[2])
	}
}

func TestSendAndMarkRead(t *testing.T) {
	t.Parallel()
	c, f := newTestClient(t, nil)
	ctx := context.Background()

	ev, err := c.Send(ctx, dmRoom, "hello **world**")
	if err != nil || ev != "$sent" {
		t.Fatalf("Send = %q, %v", ev, err)
	}
	last, err := c.MarkRead(ctx, dmRoom)
	if err != nil || last != "$3" {
		t.Fatalf("MarkRead = %q, %v", last, err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasPrefix(f.sent[0], "PUT /_matrix/client/v3/rooms/!dm:hs/send/m.room.message/") {
		t.Fatalf("send path: %v", f.sent)
	}
	if f.body[0]["body"] != "hello **world**" || !strings.Contains(fmt.Sprint(f.body[0]["formatted_body"]), "<strong>world</strong>") {
		t.Fatalf("body must carry plain Markdown and rendered HTML: %v", f.body[0])
	}
	if len(f.sent) < 2 || !strings.HasSuffix(f.sent[1], "/receipt/m.read/$3") {
		t.Fatalf("mark read must post an m.read receipt for the latest event: %v", f.sent)
	}
}

// An encrypted room must never receive plaintext, even when the client cannot encrypt.
func TestSendRefusesPlaintextIntoEncryptedRoom(t *testing.T) {
	t.Parallel()
	c, f := newTestClient(t, nil)

	_, err := c.Send(context.Background(), secret, "hello")
	if !errors.Is(err, ErrCannotEncrypt) {
		t.Fatalf("want ErrCannotEncrypt, got %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) != 0 {
		t.Fatalf("nothing may be sent, got %v", f.sent)
	}
}

func TestSendFile(t *testing.T) {
	t.Parallel()
	c, f := newTestClient(t, nil)

	ev, err := c.SendFile(context.Background(), dmRoom, "cert.p12", "application/x-pkcs12", []byte("p12 bytes"))
	if err != nil || ev != "$sent" {
		t.Fatalf("SendFile = %q, %v", ev, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) != 2 || f.sent[0] != "POST /_matrix/media/v3/upload" ||
		!strings.HasPrefix(f.sent[1], "PUT /_matrix/client/v3/rooms/!dm:hs/send/m.room.message/") {
		t.Fatalf("want upload then send: %v", f.sent)
	}
	if f.body[0]["content_type"] != "application/x-pkcs12" || f.body[0]["filename"] != "cert.p12" {
		t.Fatalf("upload: %v", f.body[0])
	}
	b := f.body[1]
	info, _ := b["info"].(map[string]any)
	if b["msgtype"] != "m.file" || b["body"] != "cert.p12" || b["url"] != "mxc://hs/file" || info["size"] != float64(9) {
		t.Fatalf("file message: %v", b)
	}
}

// An encrypted room must never get a plaintext upload, nor a message pointing at one.
func TestSendFileRefusesPlaintextIntoEncryptedRoom(t *testing.T) {
	t.Parallel()
	c, f := newTestClient(t, nil)

	_, err := c.SendFile(context.Background(), secret, "cert.p12", "", []byte("p12 bytes"))
	if !errors.Is(err, ErrCannotEncrypt) {
		t.Fatalf("want ErrCannotEncrypt, got %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) != 0 {
		t.Fatalf("nothing may be uploaded or sent, got %v", f.sent)
	}
}
