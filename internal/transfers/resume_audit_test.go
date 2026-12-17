package transfers

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kiesxoxo/slskdpp/internal/protocol"
)

func TestAuditResumeChanged(t *testing.T) {
	e := newEnv(t)
	v := e.enqueue("bob", remote, 200000)
	for i, size := range []int{200000, 210000} {
		token := uint32(i + 1)
		e.expect("bob", protocol.QueueUpload{Filename: remote})
		e.m.HandlePeer("bob", protocol.TransferRequest{Direction: protocol.TransferUpload, Token: token, Filename: remote, Size: uint64(size)})
		e.expect("bob", protocol.TransferResponse{Token: token, Allowed: true})
		e.waitState(v.ID, StateInitializing)
		cut := -1
		if i == 0 {
			cut = 80000
		}
		off := e.upload("bob", token, bytes.Repeat([]byte{byte('A' + i)}, size), cut)
		t.Log("offset", off)
	}
	done := e.waitState(v.ID, StateCompleted)
	got, err := os.ReadFile(filepath.Join(e.dir, "downloads", "Album", "01 - Song.flac"))
	if err != nil {
		t.Fatal(err)
	}
	t.Log("state", done.State, "size", len(got), "old bytes", bytes.Count(got, []byte("A")), "new bytes", bytes.Count(got, []byte("B")))
	if !bytes.Equal(got, bytes.Repeat([]byte("B"), 210000)) {
		t.Error("wrong contents")
	}
}

// A regular file occupies a directory component. Placement must report the error promptly.
func TestAuditDestinationConflict(t *testing.T) {
	e := newEnv(t)
	parent := filepath.Join(e.dir, "downloads", "Album")
	if err := os.MkdirAll(filepath.Dir(parent), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(parent, []byte("existing"), 0644); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(e.dir, "test.part")
	if err := os.WriteFile(part, []byte("audio"), 0644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := e.m.place(part, 5, "Album/song.flac"); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected placement error")
		}
	case <-time.After(500 * time.Millisecond):
		t.Error("placement stuck on a non-directory parent")
		// Let the old implementation release its placement lock before cleanup.
		if err := os.Rename(parent, parent+".old"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("placement still stuck")
		}
	}
}

func TestQueueSilenceRetry(t *testing.T) {
	e := newEnv(t)
	v := e.enqueue("bob", remote, 5000)
	e.expect("bob", protocol.QueueUpload{Filename: remote})
	e.waitState(v.ID, StateRemoteQueued)
	e.m.mu.Lock()
	e.m.cfg.QueueTimeout = time.Hour
	e.m.downloads[v.ID].lastQueueAck = time.Now().Add(-2 * time.Hour)
	e.m.mu.Unlock()
	e.expect("bob", protocol.QueueUpload{Filename: remote})
	got := e.waitState(v.ID, StateRemoteQueued)
	if got.Attempts != 1 {
		t.Errorf("attempts %d", got.Attempts)
	}
	e.m.HandlePeer("bob", protocol.PlaceInQueueResponse{Filename: remote, Place: 42})
	if got, _ = e.m.Get(v.ID); got.QueuePlace != 42 {
		t.Errorf("acknowledgement lost: %+v", got)
	}
}
