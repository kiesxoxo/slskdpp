package api

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kiesxoxo/slskdpp/internal/client"
	"github.com/kiesxoxo/slskdpp/internal/events"
	"github.com/kiesxoxo/slskdpp/internal/hooks"
	"github.com/kiesxoxo/slskdpp/internal/protocol"
	"github.com/kiesxoxo/slskdpp/internal/search"
	"github.com/kiesxoxo/slskdpp/internal/shares"
	"github.com/kiesxoxo/slskdpp/internal/store"
	"github.com/kiesxoxo/slskdpp/internal/transfers"
	"github.com/kiesxoxo/slskdpp/internal/wishlist"
)

type fakeNet struct {
	loggedIn bool
	token    uint32

	mu         sync.Mutex
	paused     bool // disconnected through the API
	listenIP   string
	listenPort uint32
}

// UserStatus: "ghost" is offline, "vip" privileged, everyone else online.
func (n *fakeNet) UserStatus(ctx context.Context, u string) (protocol.UserStatusResponse, error) {
	st := protocol.UserStatusResponse{Username: u, Status: protocol.StatusOnline, Privileged: u == "vip"}
	if u == "ghost" {
		st.Status = protocol.StatusOffline
	}
	return st, nil
}

func (n *fakeNet) PeerAddress(ctx context.Context, u string) (protocol.PeerAddress, error) {
	if u == "ghost" {
		return protocol.PeerAddress{}, client.ErrUserOffline
	}
	return protocol.PeerAddress{Username: u, IP: netip.MustParseAddr("192.0.2.7"), Port: 2234}, nil
}

// BrowseStatus: a browse of "bob" is a quarter done.
func (n *fakeNet) BrowseStatus(u string) (client.BrowseProgress, bool) {
	if u != "bob" {
		return client.BrowseProgress{}, false
	}
	return client.BrowseProgress{Username: u, Bytes: 50, Size: 200}, true
}

func (n *fakeNet) ServerStatus() client.ServerStatus {
	n.mu.Lock()
	defer n.mu.Unlock()
	st := client.ServerStatus{Addr: "server.example:2242", LoggedIn: n.loggedIn && !n.paused, Paused: n.paused}
	if st.LoggedIn {
		st.Remote = &net.TCPAddr{IP: net.IPv4(198, 51, 100, 1), Port: 2242}
	}
	return st
}

func (n *fakeNet) Connect() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.paused {
		n.paused = false
		return false
	}
	return !n.loggedIn
}

func (n *fakeNet) DistribParent() string { return "parent" }

func (n *fakeNet) SetListen(ip string, port uint32) error {
	if port == 1 {
		return errors.New("port 1 is taken")
	}
	n.mu.Lock()
	n.listenIP, n.listenPort = ip, port
	n.mu.Unlock()
	return nil
}

func (n *fakeNet) ListenAddr() (string, uint32) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.listenPort == 0 {
		return "", 2234
	}
	return n.listenIP, n.listenPort
}

func (n *fakeNet) Disconnect() {
	n.mu.Lock()
	n.paused = true
	n.mu.Unlock()
}

func (n *fakeNet) Username() string            { return "me" }
func (n *fakeNet) LoggedIn() bool              { return n.loggedIn }
func (n *fakeNet) NewToken() uint32            { n.token++; return n.token }
func (n *fakeNet) Search(uint32, string) error { return nil }
func (n *fakeNet) UserInfo(ctx context.Context, u string) (protocol.UserInfoResponse, error) {
	return protocol.UserInfoResponse{Description: "hello from " + u, UploadSlots: 3}, nil
}

func (n *fakeNet) Browse(ctx context.Context, u string) (protocol.SharedFileListResponse, error) {
	if u == "ghost" {
		return protocol.SharedFileListResponse{}, fmt.Errorf("browse: %w", client.ErrUserOffline)
	}
	return protocol.SharedFileListResponse{Dirs: []protocol.Directory{{
		Name:  `@@x\Music\Album`,
		Files: []protocol.File{{Name: `@@x\Music\Album\01.flac`, Size: 100, Attrs: []protocol.FileAttribute{{Code: protocol.AttrDuration, Value: 60}}}},
	}}}, nil
}

// FolderContents lists bare file names, like real clients. "@@x\\Gone"
// cannot be listed.
func (n *fakeNet) FolderContents(ctx context.Context, u, folder string) (protocol.FolderContentsResponse, error) {
	if folder == `@@x\Gone` {
		return protocol.FolderContentsResponse{}, errors.New("peer did not answer")
	}
	return protocol.FolderContentsResponse{Folder: folder, Dirs: []protocol.Directory{
		{Name: folder, Files: []protocol.File{{Name: "01.flac", Size: 10}, {Name: "02.flac", Size: 20}}},
		{Name: folder + `\Scans`, Files: []protocol.File{{Name: "front.jpg", Size: 5}}},
		{Name: `@@x\Elsewhere`, Files: []protocol.File{{Name: "nope.mp3", Size: 1}}},
	}}, nil
}

func (n *fakeNet) SendPeer(context.Context, string, protocol.PeerMessage) error { return nil }
func (n *fakeNet) WatchUser(string) error                                       { return nil }
func (n *fakeNet) ConnectFile(context.Context, string, uint32) (net.Conn, error) {
	return nil, errors.New("no file connections in tests")
}

type env struct {
	srv  *httptest.Server
	net  *fakeNet
	mgr  *search.Manager
	dl   *transfers.Manager
	up   *transfers.Uploads
	idx  *shares.Index
	dir  string
	bus  *events.Bus
	http *http.Client // carries the session cookie once logged in
}

func newEnv(t *testing.T) *env { t.Helper(); return newEnvWith(t, nil) }

// newEnvWith is newEnv with edit applied to the API's config and deps.
func newEnvWith(t *testing.T, edit func(*Config, *Deps)) *env {
	t.Helper()
	e := &env{net: &fakeNet{loggedIn: true}, bus: events.NewBus()}
	e.mgr = search.NewManager(e.net, search.Options{
		OnHit: func(s *search.Search, h search.FolderHit) {
			e.bus.Publish(events.Event{Type: events.TypeSearchHit, Search: s.ID, Data: events.SearchHit{SearchID: s.ID, Hit: h}})
		},
	})
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e.dl, err = transfers.New(transfers.Config{DownloadDir: dir, IncompleteDir: dir}, db, e.net, e.mgr)
	if err != nil {
		t.Fatal(err)
	}
	e.dir = dir
	os.MkdirAll(filepath.Join(dir, "music", "Album"), 0o755)
	os.WriteFile(filepath.Join(dir, "music", "Album", "song.mp3"), []byte("abc"), 0o644)
	e.idx, err = shares.Open(shares.Config{Roots: []shares.Root{shares.ParseRoot(filepath.Join(dir, "music"))}}, db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go e.idx.Run(ctx)
	e.up = transfers.NewUploads(transfers.UploadConfig{}, e.net, e.idx)
	ui := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><title>app</title>")},
		"assets/app.js": {Data: []byte("console.log(1)")},
	}
	cfg := Config{Username: "admin", Password: "secret", SessionKey: []byte("0123456789abcdef0123456789abcdef"), UI: ui,
		APIKeys: []string{"config-key-123"}, DownloadDir: filepath.Join(dir, "downloads"), IncompleteDir: filepath.Join(dir, "incomplete")}
	deps := Deps{Net: e.net, Searches: e.mgr, Downloads: e.dl, Uploads: e.up, Shares: e.idx,
		Hooks: hooks.New(hooks.Config{OnDownload: "echo ok $SLSKDPP_EVENT"}), Bus: e.bus, DB: db,
		Wishlist: wishlist.New(wishlist.Config{Interval: time.Hour}, db, e.mgr, e.net, e.dl)}
	if edit != nil {
		edit(&cfg, &deps)
	}
	h, err := New(cfg, deps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	e.srv = httptest.NewServer(h)
	t.Cleanup(e.srv.Close)
	jar, _ := cookiejar.New(nil)
	e.http = &http.Client{Jar: jar}
	return e
}

func (e *env) do(t *testing.T, method, path string, body any) (*http.Response, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func (e *env) login(t *testing.T) {
	t.Helper()
	if resp, b := e.do(t, "POST", "/api/v1/session", credentials{"admin", "secret"}); resp.StatusCode != 200 {
		t.Fatalf("login: %d %s", resp.StatusCode, b)
	}
}

// tamperSignature changes a signed token's MAC, not just unused Base64 bits.
func tamperSignature(t *testing.T, token string) string {
	t.Helper()
	i := strings.LastIndexByte(token, '.') + 1
	mac, err := base64.RawURLEncoding.DecodeString(token[i:])
	if i == 0 || err != nil || len(mac) == 0 {
		t.Fatal("missing or malformed test signature")
	}
	mac[0] ^= 1
	return token[:i] + base64.RawURLEncoding.EncodeToString(mac)
}

func TestSessionEncoding(t *testing.T) {
	// Fixed inputs reproduce the former TestAuth failure: replacing the
	// signature suffix "xw" with "xx" leaves the decoded MAC unchanged.
	a := &API{
		cfg: Config{Username: "admin", Password: "secret", SessionKey: []byte("test-key")},
		now: func() time.Time { return time.Unix(1800000000, 0) },
	}
	token := a.signSession("admin", time.Unix(1800000429, 0))
	payload, sig, _ := strings.Cut(token, ".")
	if !strings.HasSuffix(sig, "xw") || !strings.HasSuffix(payload, "Q") {
		t.Fatal("fixture no longer exercises alternate encodings")
	}
	if user, ok := a.verifySession(token); !ok || user != "admin" {
		t.Fatal("valid session rejected")
	}
	for name, invalid := range map[string]string{
		"noncanonical signature": token[:len(token)-2] + "xx",
		"noncanonical payload":   payload[:len(payload)-1] + "R." + sig,
		"line break":             token + "\n",
		"changed MAC":            tamperSignature(t, token),
		"changed expiry":         base64.RawURLEncoding.EncodeToString([]byte("admin|1800000430")) + "." + sig,
	} {
		if _, ok := a.verifySession(invalid); ok {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestAuth(t *testing.T) {
	e := newEnv(t)
	if resp, _ := e.do(t, "GET", "/api/v1/server", nil); resp.StatusCode != 401 {
		t.Errorf("unauthenticated: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/session", credentials{"admin", "nope"}); resp.StatusCode != 401 {
		t.Errorf("wrong password: %d", resp.StatusCode)
	}
	resp, _ := e.do(t, "POST", "/api/v1/session", credentials{"admin", "secret"})
	if resp.StatusCode != 200 {
		t.Fatalf("login: %d", resp.StatusCode)
	}
	c := resp.Cookies()[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie flags %+v", c)
	}
	resp, b := e.do(t, "GET", "/api/v1/server", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"connected":true`) {
		t.Errorf("server state: %d %s", resp.StatusCode, b)
	}

	// A tampered cookie is refused.
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/session", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tamperSignature(t, c.Value)})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Errorf("tampered cookie: %d", resp.StatusCode)
	}

	// Writes from other origins are refused even with a valid cookie,
	// including other subdomains of the same site.
	for _, site := range []string{"cross-site", "same-site"} {
		req, _ = http.NewRequest("DELETE", e.srv.URL+"/api/v1/searches/1", nil)
		req.Header.Set("Sec-Fetch-Site", site)
		if resp, _ := e.http.Do(req); resp.StatusCode != 403 {
			t.Errorf("%s write: %d", site, resp.StatusCode)
		}
	}
	req, _ = http.NewRequest("DELETE", e.srv.URL+"/api/v1/searches/1", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if resp, _ := e.http.Do(req); resp.StatusCode == 403 {
		t.Error("same-origin write refused")
	}

	if resp, _ := e.do(t, "DELETE", "/api/v1/session", nil); resp.StatusCode != 204 {
		t.Errorf("logout: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", "/api/v1/session", nil); resp.StatusCode != 401 {
		t.Errorf("after logout: %d", resp.StatusCode)
	}
}

func TestLoginRateLimit(t *testing.T) {
	e := newEnv(t)
	for range maxLoginFailures {
		e.do(t, "POST", "/api/v1/session", credentials{"admin", "guess"})
	}
	resp, _ := e.do(t, "POST", "/api/v1/session", credentials{"admin", "secret"})
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Errorf("after %d failures: %d", maxLoginFailures, resp.StatusCode)
	}
}

func TestSessionExpiry(t *testing.T) {
	a := &API{cfg: Config{Username: "admin", SessionKey: []byte("k")}, now: time.Now}
	tok := a.signSession("admin", time.Now().Add(time.Hour))
	if _, ok := a.verifySession(tok); !ok {
		t.Error("fresh token rejected")
	}
	if _, ok := a.verifySession(a.signSession("admin", time.Now().Add(-time.Second))); ok {
		t.Error("expired token accepted")
	}
	a.cfg.Password = "changed"
	if _, ok := a.verifySession(tok); ok {
		t.Error("token from before a password change accepted")
	}
	a.cfg.Password = ""
	a.cfg.Username = "renamed"
	if _, ok := a.verifySession(tok); ok {
		t.Error("token for old username accepted")
	}
}

func TestLoginLimitIPv6(t *testing.T) {
	l := newLoginLimiter()
	now := time.Now()
	// One host picks addresses across its /64 at will.
	for i := range maxLoginFailures {
		l.fail(fmt.Sprintf("2001:db8:1:2::%x", i+1), now)
	}
	if l.blocked("2001:db8:1:2:ffff::1", now) == 0 {
		t.Error("another address in the same /64 is not blocked")
	}
	if l.blocked("2001:db8:1:3::1", now) != 0 {
		t.Error("another /64 is blocked")
	}
	for range maxLoginFailures {
		l.fail("192.0.2.1", now)
	}
	if l.blocked("192.0.2.2", now) != 0 {
		t.Error("a neighbouring IPv4 address is blocked")
	}
}

func TestSearches(t *testing.T) {
	e := newEnv(t)
	e.login(t)

	resp, b := e.do(t, "POST", "/api/v1/searches", map[string]string{"query": "portishead dummy"})
	if resp.StatusCode != 201 {
		t.Fatalf("start: %d %s", resp.StatusCode, b)
	}
	var sv searchView
	json.Unmarshal(b, &sv)
	if sv.Query != "portishead dummy" || !sv.Active {
		t.Errorf("view %+v", sv)
	}
	e.mgr.HandleResponse("bob", protocol.FileSearchResponse{Token: sv.ID, SlotFree: true, Files: []protocol.File{
		{Name: `@@b\Portishead\Dummy\01.mp3`, Size: 5e6, Attrs: []protocol.FileAttribute{{Code: protocol.AttrBitRate, Value: 320}}},
		{Name: `@@b\Portishead\Dummy\02.mp3`, Size: 5e6, Attrs: []protocol.FileAttribute{{Code: protocol.AttrBitRate, Value: 320}}},
	}})

	base := fmt.Sprintf("/api/v1/searches/%d", sv.ID)
	var hits []search.FolderHit
	_, b = e.do(t, "GET", base+"/hits", nil)
	json.Unmarshal(b, &hits)
	if len(hits) != 1 || hits[0].User != "bob" || hits[0].AlbumKey == "" {
		t.Fatalf("hits %s", b)
	}
	var albums []search.Album
	_, b = e.do(t, "GET", base+"/albums?formats=mp3&min_bitrate=256&free_slot_only=true", nil)
	json.Unmarshal(b, &albums)
	if len(albums) != 1 || len(albums[0].Sources) != 1 {
		t.Errorf("albums %s", b)
	}
	_, b = e.do(t, "GET", base+"/albums?formats=flac", nil)
	if strings.TrimSpace(string(b)) != "[]" {
		t.Errorf("filtered albums %s, want []", b)
	}
	if resp, _ := e.do(t, "GET", base+"/albums?min_files=x", nil); resp.StatusCode != 400 {
		t.Errorf("bad filter: %d", resp.StatusCode)
	}

	_, b = e.do(t, "GET", "/api/v1/searches", nil)
	if !strings.Contains(string(b), `"files":2`) {
		t.Errorf("list %s", b)
	}
	if resp, _ := e.do(t, "DELETE", base, nil); resp.StatusCode != 204 {
		t.Errorf("delete: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", base, nil); resp.StatusCode != 404 {
		t.Errorf("after delete: %d", resp.StatusCode)
	}

	e.net.loggedIn = false
	if resp, _ := e.do(t, "POST", "/api/v1/searches", map[string]string{"query": "x"}); resp.StatusCode != 503 {
		t.Errorf("search while offline: %d", resp.StatusCode)
	}
}

func TestEventStream(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	s1, _ := e.mgr.Start("one")
	s2, _ := e.mgr.Start("two")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/api/v1/events?search=%d", e.srv.URL, s1.ID), nil)
	resp, err := e.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	rd := bufio.NewReader(resp.Body)
	next := func() (typ, data string) {
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				t.Fatalf("stream: %v", err)
			}
			line = strings.TrimRight(line, "\n")
			switch {
			case strings.HasPrefix(line, "event: "):
				typ = line[7:]
			case strings.HasPrefix(line, "data: "):
				data = line[6:]
			case line == "" && typ != "":
				return typ, data
			}
		}
	}
	if typ, data := next(); typ != events.TypeServerState || !strings.Contains(data, `"connected":true`) {
		t.Errorf("first event %s %s", typ, data)
	}
	// The other search's hit must not reach this stream.
	e.mgr.HandleResponse("x", protocol.FileSearchResponse{Token: s2.ID, Files: []protocol.File{{Name: `@@x\Other\a.mp3`}}})
	e.mgr.HandleResponse("y", protocol.FileSearchResponse{Token: s1.ID, Files: []protocol.File{{Name: `@@y\Mine\a.mp3`}}})
	typ, data := next()
	var hit events.SearchHit
	json.Unmarshal([]byte(data), &hit)
	if typ != events.TypeSearchHit || hit.SearchID != s1.ID || hit.Hit.User != "y" {
		t.Errorf("hit event %s %s", typ, data)
	}
}

func TestUsers(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	resp, b := e.do(t, "GET", "/api/v1/users/bob/browse", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"name":"01.flac"`) || !strings.Contains(string(b), `"duration":60`) {
		t.Errorf("browse: %d %s", resp.StatusCode, b)
	}
	if resp, _ := e.do(t, "GET", "/api/v1/users/ghost/browse", nil); resp.StatusCode != 404 {
		t.Errorf("offline browse: %d", resp.StatusCode)
	}
	path := `@@x\Music`
	resp, b = e.do(t, "GET", "/api/v1/users/bob/folder?path="+url.QueryEscape(path), nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"folder":"@@x\\Music"`) {
		t.Errorf("folder: %d %s", resp.StatusCode, b)
	}
	if resp, _ := e.do(t, "GET", "/api/v1/users/bob/folder", nil); resp.StatusCode != 400 {
		t.Errorf("folder without path: %d", resp.StatusCode)
	}
	resp, b = e.do(t, "GET", "/api/v1/users/a%20b/info", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "hello from a b") {
		t.Errorf("info: %d %s", resp.StatusCode, b)
	}
}

func TestGzip(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	// Go's client adds Accept-Encoding: gzip and transparently inflates;
	// Uncompressed reports that the server sent it compressed.
	big := strings.Repeat("x", 4096)
	s, _ := e.mgr.Start(big)
	e.mgr.HandleResponse("u", protocol.FileSearchResponse{Token: s.ID, Files: []protocol.File{{Name: `@@u\` + big + `\a.mp3`}}})
	resp, _ := e.do(t, "GET", fmt.Sprintf("/api/v1/searches/%d/hits", s.ID), nil)
	if !resp.Uncompressed {
		t.Error("large response not gzipped")
	}
}

func TestStatic(t *testing.T) {
	e := newEnv(t)
	for path, want := range map[string]string{
		"/":              "<title>app</title>",
		"/search/12":     "<title>app</title>",
		"/assets/app.js": "console.log",
	} {
		resp, b := e.do(t, "GET", path, nil)
		if resp.StatusCode != 200 || !strings.Contains(string(b), want) {
			t.Errorf("%s: %d %s", path, resp.StatusCode, b)
		}
		if path == "/assets/app.js" && !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
			t.Errorf("asset cache header %q", resp.Header.Get("Cache-Control"))
		}
	}
	if resp, b := e.do(t, "GET", "/api/v1/nope", nil); resp.StatusCode != 404 || !strings.Contains(string(b), "error") {
		t.Errorf("unknown API path: %d %s", resp.StatusCode, b)
	}

	h, _ := New(Config{}, Deps{Net: e.net, Searches: e.mgr, Downloads: e.dl, Bus: e.bus})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "not built") {
		t.Errorf("placeholder: %d %s", rec.Code, rec.Body)
	}
}

func TestDownloads(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	var views []transfers.View

	// A folder download asks the peer for the full listing (bare names,
	// subfolders included) instead of trusting the search's files.
	resp, b := e.do(t, "POST", "/api/v1/downloads/folder", map[string]any{
		"username": "bob", "folder": `@@x\Album`,
		"files": []transfers.FileRequest{{Path: `@@x\Album\01.flac`, Size: 10}},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("folder: %d %s", resp.StatusCode, b)
	}
	json.Unmarshal(b, &views)
	var paths []string
	for _, v := range views {
		paths = append(paths, v.Filename+" -> "+v.Folder+"/"+v.Name)
	}
	want := []string{`@@x\Album\01.flac -> Album/01.flac`, `@@x\Album\02.flac -> Album/02.flac`, `@@x\Album\Scans\front.jpg -> Album/Scans/front.jpg`}
	if strings.Join(paths, "|") != strings.Join(want, "|") {
		t.Errorf("folder files\n got %v\nwant %v", paths, want)
	}

	// When the peer cannot list the folder, the request's files are used.
	resp, b = e.do(t, "POST", "/api/v1/downloads/folder", map[string]any{
		"username": "bob", "folder": `@@x\Gone`,
		"files": []transfers.FileRequest{{Path: `@@x\Gone\a.mp3`, Size: 3}},
	})
	if resp.StatusCode != 201 || !strings.Contains(string(b), `a.mp3`) {
		t.Errorf("fallback: %d %s", resp.StatusCode, b)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/downloads/folder", map[string]any{"username": "bob", "folder": `@@x\Gone`}); resp.StatusCode != 502 {
		t.Errorf("unlistable folder without files: %d", resp.StatusCode)
	}

	resp, b = e.do(t, "POST", "/api/v1/downloads", map[string]any{"username": "carol", "files": []transfers.FileRequest{{Path: `@@c\Single\x.mp3`, Size: 9}}})
	if resp.StatusCode != 201 {
		t.Fatalf("files: %d %s", resp.StatusCode, b)
	}
	json.Unmarshal(b, &views)
	id := views[0].ID

	_, b = e.do(t, "GET", "/api/v1/downloads", nil)
	json.Unmarshal(b, &views)
	if len(views) != 5 {
		t.Errorf("%d downloads listed", len(views))
	}

	base := fmt.Sprintf("/api/v1/downloads/%d", id)
	if resp, _ := e.do(t, "POST", base+"/cancel", nil); resp.StatusCode != 204 {
		t.Errorf("cancel: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", base+"/cancel", nil); resp.StatusCode != 409 {
		t.Errorf("cancel twice: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", base+"/retry", nil); resp.StatusCode != 204 {
		t.Errorf("retry: %d", resp.StatusCode)
	}
	e.do(t, "POST", base+"/cancel", nil)
	if resp, b := e.do(t, "POST", "/api/v1/downloads/clear", map[string]any{"states": []string{"cancelled"}}); resp.StatusCode != 200 || !strings.Contains(string(b), `"removed":1`) {
		t.Errorf("clear: %d %s", resp.StatusCode, b)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/downloads/clear", map[string]any{"states": []string{"queued"}}); resp.StatusCode != 400 {
		t.Errorf("clearing active downloads: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "DELETE", fmt.Sprintf("/api/v1/downloads/%d", views[0].ID), nil); resp.StatusCode != 204 {
		t.Errorf("remove: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "DELETE", base, nil); resp.StatusCode != 404 {
		t.Errorf("remove missing: %d", resp.StatusCode)
	}
}

func TestBrowseBuildsFullPaths(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	_, b := e.do(t, "GET", "/api/v1/users/bob/folder?path="+url.QueryEscape(`@@x\Album`), nil)
	if !strings.Contains(string(b), `"path":"@@x\\Album\\01.flac"`) {
		t.Errorf("folder listing paths: %s", b)
	}
}

func TestShares(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	deadline := time.Now().Add(5 * time.Second)
	for e.idx.Stats().Files != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_, b := e.do(t, "GET", "/api/v1/shares", nil)
	if !strings.Contains(string(b), `"alias":"music"`) || !strings.Contains(string(b), `"files":1`) || !strings.Contains(string(b), `"from_config":true`) {
		t.Errorf("shares: %s", b)
	}

	other := filepath.Join(e.dir, "other")
	os.MkdirAll(other, 0o755)
	if resp, b := e.do(t, "POST", "/api/v1/shares", map[string]string{"path": "relative/dir"}); resp.StatusCode != 400 {
		t.Errorf("relative path: %d %s", resp.StatusCode, b)
	}
	if resp, b := e.do(t, "POST", "/api/v1/shares", map[string]string{"path": other, "alias": "Extra"}); resp.StatusCode != 201 || !strings.Contains(string(b), `"alias":"Extra"`) {
		t.Errorf("add: %d %s", resp.StatusCode, b)
	}
	if resp, _ := e.do(t, "DELETE", "/api/v1/shares/music", nil); resp.StatusCode != 409 {
		t.Errorf("removing config share: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "DELETE", "/api/v1/shares/Extra", nil); resp.StatusCode != 204 {
		t.Errorf("remove: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/shares/rescan", nil); resp.StatusCode != 202 {
		t.Errorf("rescan: %d", resp.StatusCode)
	}

	resp, b := e.do(t, "GET", "/api/v1/folders?path="+url.QueryEscape(e.dir), nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"folders":["music","other"]`) {
		t.Errorf("folders: %d %s", resp.StatusCode, b)
	}
}

func TestUploadsEndpoint(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	deadline := time.Now().Add(5 * time.Second)
	for e.idx.Stats().Files != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	e.up.HandlePeer("bob", protocol.QueueUpload{Filename: `music\Album\song.mp3`})
	_, b := e.do(t, "GET", "/api/v1/uploads", nil)
	if !strings.Contains(string(b), `"username":"bob"`) || !strings.Contains(string(b), `"slots":2`) {
		t.Errorf("uploads: %s", b)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/uploads/1/cancel", nil); resp.StatusCode != 204 {
		t.Errorf("cancel: %d", resp.StatusCode)
	}
	if resp, b := e.do(t, "POST", "/api/v1/uploads/clear", nil); !strings.Contains(string(b), `"removed":1`) {
		t.Errorf("clear: %d %s", resp.StatusCode, b)
	}
}

func TestHooksEndpoints(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	if _, b := e.do(t, "GET", "/api/v1/hooks", nil); !strings.Contains(string(b), `"on_download":"echo ok $SLSKDPP_EVENT"`) {
		t.Errorf("hooks: %s", b)
	}
	if _, b := e.do(t, "POST", "/api/v1/hooks/test", nil); !strings.Contains(string(b), `"output":"ok test"`) || !strings.Contains(string(b), `"ok":true`) {
		t.Errorf("test hooks: %s", b)
	}
}

func TestAPIKeys(t *testing.T) {
	e := newEnv(t)
	withKey := func(method, path, key string, bearer bool) *http.Response {
		req, _ := http.NewRequest(method, e.srv.URL+path, nil)
		if bearer {
			req.Header.Set("Authorization", "Bearer "+key)
		} else {
			req.Header.Set("X-API-Key", key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}

	if resp := withKey("GET", "/api/v1/searches", "config-key-123", false); resp.StatusCode != 200 {
		t.Errorf("config key: %d", resp.StatusCode)
	}
	if resp := withKey("GET", "/api/v1/searches", "nope", true); resp.StatusCode != 401 {
		t.Errorf("bad key: %d", resp.StatusCode)
	}

	e.login(t)
	resp, b := e.do(t, "POST", "/api/v1/apikeys", map[string]string{"name": "lidarr"})
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %s", resp.StatusCode, b)
	}
	var created struct {
		ID     int64  `json:"id"`
		Key    string `json:"key"`
		Prefix string `json:"prefix"`
	}
	json.Unmarshal(b, &created)
	if !strings.HasPrefix(created.Key, keyPrefix) || len(created.Key) < 50 || !strings.HasPrefix(created.Key, created.Prefix) {
		t.Fatalf("created %+v", created)
	}
	for _, bearer := range []bool{false, true} {
		if resp := withKey("GET", "/api/v1/downloads", created.Key, bearer); resp.StatusCode != 200 {
			t.Errorf("new key (bearer %v): %d", bearer, resp.StatusCode)
		}
	}
	// Keys work for writes without CSRF checks, but cannot manage keys.
	if resp := withKey("POST", "/api/v1/downloads/clear", created.Key, false); resp.StatusCode != 200 {
		t.Errorf("write with key: %d", resp.StatusCode)
	}
	if resp := withKey("GET", "/api/v1/apikeys", created.Key, false); resp.StatusCode != 403 {
		t.Errorf("key listing keys: %d", resp.StatusCode)
	}

	_, b = e.do(t, "GET", "/api/v1/apikeys", nil)
	if strings.Contains(string(b), created.Key) || !strings.Contains(string(b), `"name":"lidarr"`) || !strings.Contains(string(b), `"from_config":true`) || !strings.Contains(string(b), `"last_used"`) {
		t.Errorf("list: %s", b)
	}
	if resp, _ := e.do(t, "DELETE", fmt.Sprintf("/api/v1/apikeys/%d", created.ID), nil); resp.StatusCode != 204 {
		t.Errorf("revoke: %d", resp.StatusCode)
	}
	if resp := withKey("GET", "/api/v1/downloads", created.Key, false); resp.StatusCode != 401 {
		t.Errorf("revoked key: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "DELETE", "/api/v1/apikeys/-1", nil); resp.StatusCode != 404 {
		t.Errorf("revoking a config key: %d", resp.StatusCode)
	}
}

func TestWishlistEndpoints(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	resp, b := e.do(t, "POST", "/api/v1/wishlist", map[string]any{
		"query": "aphex twin drukqs", "auto_download": true, "filter": map[string]any{"formats": []string{"flac"}, "min_files": 10},
	})
	if resp.StatusCode != 201 || !strings.Contains(string(b), `"formats":["flac"]`) || !strings.Contains(string(b), `"enabled":true`) {
		t.Fatalf("add: %d %s", resp.StatusCode, b)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/wishlist", map[string]any{"query": "  "}); resp.StatusCode != 400 {
		t.Errorf("empty query: %d", resp.StatusCode)
	}
	resp, b = e.do(t, "PATCH", "/api/v1/wishlist/1", map[string]any{"enabled": false})
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"enabled":false`) || !strings.Contains(string(b), `"auto_download":true`) {
		t.Errorf("update: %d %s", resp.StatusCode, b)
	}
	_, b = e.do(t, "GET", "/api/v1/wishlist", nil)
	if !strings.Contains(string(b), `"interval_seconds":3600`) || !strings.Contains(string(b), `"query":"aphex twin drukqs"`) {
		t.Errorf("list: %s", b)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/wishlist/1/search", nil); resp.StatusCode != 202 {
		t.Errorf("search now: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "DELETE", "/api/v1/wishlist/1", nil); resp.StatusCode != 204 {
		t.Errorf("delete: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "PATCH", "/api/v1/wishlist/1", map[string]any{}); resp.StatusCode != 404 {
		t.Errorf("update missing: %d", resp.StatusCode)
	}
}
