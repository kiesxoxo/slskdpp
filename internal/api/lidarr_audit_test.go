package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kiesxoxo/slskdpp/internal/protocol"
)

func TestAuditLidarrRoutes(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	for _, p := range []string{"application", "options", "transfers/downloads"} {
		res, _ := e.do(t, "GET", "/api/v0/"+p+"/", nil)
		if res.StatusCode != http.StatusOK {
			t.Errorf("%s/ returned %d", p, res.StatusCode)
		}
	}
}

func TestAuditLidarrBatch(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	const path = "/api/v0/transfers/downloads/batches"
	for i, id := range []string{"da04918f-5159-44f1-b054-58a85ae01111", "da04918f-5159-44f1-b054-58a85ae02222"} {
		req := map[string]any{"id": id, "username": "peer", "options": map[string]string{"destination": "lidarr/" + id}, "files": []any{map[string]any{"filename": "Album/1.flac", "size": 8}}}
		res, out := e.do(t, "POST", path, req)
		var post struct {
			Batch    struct{ ID string }
			Failures []struct{ Filename string }
		}
		if err := json.Unmarshal(out, &post); err != nil {
			t.Fatal(err)
		}
		if post.Batch.ID != id {
			t.Errorf("missing or incorrect batch.id for %s", id)
		}
		if i == 0 {
			if res.StatusCode != 201 {
				t.Fatalf("first batch returned %d", res.StatusCode)
			}
			_, out = e.do(t, "GET", path+"/"+id, nil)
			var got struct{ Transfers []struct{ BatchID string } }
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Transfers) != 1 || got.Transfers[0].BatchID != id {
				t.Errorf("missing transfers for first batch")
			}
		} else if res.StatusCode != 200 || len(post.Failures) != 1 || post.Failures[0].Filename != "Album/1.flac" {
			t.Errorf("repeat batch returned %d with %d failures, expected 200 with one failure", res.StatusCode, len(post.Failures))
		}
	}
}

func TestAuditStaleTransfer(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	const path = "/api/v0/transfers/downloads/"
	queue := func(user, file string) string {
		res, out := e.do(t, "POST", path+user, []any{map[string]any{"filename": file, "size": 8}})
		if res.StatusCode != 201 {
			t.Fatalf("enqueue returned %d", res.StatusCode)
		}
		var list struct {
			Directories []struct{ Files []struct{ ID string } }
		}
		_, out = e.do(t, "GET", path+user, nil)
		if err := json.Unmarshal(out, &list); err != nil {
			t.Fatal(err)
		}
		if len(list.Directories) != 1 || len(list.Directories[0].Files) != 1 {
			t.Fatalf("unexpected queue %s", out)
		}
		return list.Directories[0].Files[0].ID
	}
	first := queue("alice", "Album/1.flac")
	old := path + "alice/" + first
	if res, _ := e.do(t, "DELETE", old+"?remove=true", nil); res.StatusCode != 204 {
		t.Fatalf("remove returned %d", res.StatusCode)
	}
	if second := queue("bob", "Other/2.flac"); second == first {
		t.Errorf("recycled transfer %s", first)
	}
	if res, _ := e.do(t, "GET", old, nil); res.StatusCode != 404 {
		t.Errorf("old transfer returned %d", res.StatusCode)
	}
}

func auditSearch(t *testing.T) (*env, string, uint32) {
	t.Helper()
	e := newEnv(t)
	e.login(t)
	_, b := e.do(t, "POST", "/api/v0/searches", map[string]any{"searchText": "artist", "searchTimeout": 1000})
	var s struct {
		ID    string
		Token uint32
	}
	if err := json.Unmarshal(b, &s); err != nil || s.ID == "" {
		t.Fatalf("search failed %s", b)
	}
	return e, "/api/v0/searches/" + s.ID, s.Token
}

func TestAuditSearchDeadline(t *testing.T) {
	e, p, token := auditSearch(t)
	time.Sleep(1100 * time.Millisecond)
	var state struct {
		IsComplete bool
		FileCount  int
	}
	get := func() {
		_, b := e.do(t, "GET", p, nil)
		if err := json.Unmarshal(b, &state); err != nil || !state.IsComplete {
			t.Fatalf("expected completed search, got %s", b)
		}
	}
	get()
	before := state.FileCount
	e.mgr.HandleResponse("peer", protocol.FileSearchResponse{Token: token, Files: []protocol.File{{Name: "artist/1.flac", Size: 9}}})
	get()
	if state.FileCount != before {
		t.Errorf("completed search changed from %d to %d files", before, state.FileCount)
	}
}

func TestAuditSearchConcurrency(t *testing.T) {
	e, p, _ := auditSearch(t)
	var wg sync.WaitGroup
	for _, method := range []string{"GET", "PUT"} {
		wg.Go(func() {
			for range 10 {
				req, err := http.NewRequest(method, e.srv.URL+p, nil)
				if err != nil {
					t.Error(err)
					return
				}
				res, err := e.http.Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				res.Body.Close()
			}
		})
	}
	wg.Wait()
}

func TestLidarrIntegrationKey(t *testing.T) {
	e := newEnvWith(t, func(c *Config, _ *Deps) { c.IntegrationKeys = []string{"restricted"}; c.URLBase = "/music" })
	for path, want := range map[string]int{
		"/api/v0/application/": 200, "/api/v0/options/": 200, "/api/v0/transfers/downloads/": 200,
		"/api/v0/events": 200, "/api/v1/shares": 403, "/api/v0/logs/live": 403, "/api/v1/folders": 403,
	} {
		req, _ := http.NewRequest("GET", e.srv.URL+"/music"+path, nil)
		req.Header.Set("X-API-Key", "restricted")
		res, err := e.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != want {
			t.Errorf("%s returned %d", path, res.StatusCode)
		}
		if path == "/api/v0/application/" {
			var app struct {
				Version struct{ Current string }
				Server  struct {
					IPEndPoint string
					IsLoggedIn bool
				}
			}
			if err := json.NewDecoder(res.Body).Decode(&app); err != nil || app.Version.Current != "0.26.0" || !app.Server.IsLoggedIn || app.Server.IPEndPoint == "" {
				t.Errorf("application %+v, %v", app, err)
			}
		}
		res.Body.Close()
	}
}

func TestLidarrMixedBatch(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	const path = "/api/v0/transfers/downloads/batches/"
	const sid = "12121212-1111-4444-8888-222222222222"
	post := func(want int, names ...string) {
		files := []map[string]any{}
		for _, name := range names {
			files = append(files, map[string]any{"filename": name, "size": 8})
		}
		res, b := e.do(t, "POST", path, map[string]any{"username": "peer", "searchId": sid, "files": files, "options": map[string]string{"destination": "lidarr/id/Album/CD1"}})
		if res.StatusCode != want {
			t.Fatalf("got %d: %s", res.StatusCode, b)
		}
		if want != 207 {
			return
		}
		var result struct {
			Batch struct {
				SearchID, Direction, CreatedAt string
				Transfers                      []struct{ Filename string }
			}
			Failures []struct{ Filename string }
		}
		if err := json.Unmarshal(b, &result); err != nil {
			t.Fatal(err)
		}
		batch := result.Batch
		if batch.SearchID != sid || batch.Direction != "Download" || batch.CreatedAt == "" || len(batch.Transfers) != 1 || batch.Transfers[0].Filename != "a/2.flac" || len(result.Failures) != 1 || result.Failures[0].Filename != "a/1.flac" {
			t.Fatalf("mixed batch %s", b)
		}
	}
	post(400, "a/1.flac", "a/1.flac")
	post(201, "a/1.flac")
	post(207, "a/1.flac", "a/2.flac")
}

func TestLegacyCollision(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	file := filepath.Join(e.dir, "Album", "song.mp3")
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("abc"), 0644); err != nil {
		t.Fatal(err)
	}
	// The test manager writes to e.dir.
	res, _ := e.do(t, "POST", "/api/v0/transfers/downloads/peer", []any{map[string]any{"filename": "Album/song.mp3", "size": 9}})
	if res.StatusCode != 409 || len(e.dl.List()) != 0 {
		t.Errorf("collision returned %d", res.StatusCode)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "abc" {
		t.Fatal("existing file changed")
	}
}
