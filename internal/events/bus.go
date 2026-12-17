// Package events is an in-process publish/subscribe bus that feeds live
// updates to the web UI.
package events

import (
	"sync"

	"github.com/kiesxoxo/slskdpp/internal/search"
	"github.com/kiesxoxo/slskdpp/internal/transfers"
)

// Event types.
const (
	TypeServerState = "server.state"
	TypeSearchHit   = "search.hit"
	TypeSearchDone  = "search.done"
	// Data is a transfers.View.
	TypeDownload = "download"
	// Data is DownloadRemoved.
	TypeDownloadRemoved = "download.removed"
	// Data is DownloadCompleted, published once the file is in place.
	TypeDownloadCompleted = "download.completed"
	// Data is UploadCompleted, published once the file has been sent.
	TypeUploadCompleted = "upload.completed"
	// Data is a transfers.UploadView.
	TypeUpload = "upload"
	// Data is DownloadRemoved (an upload ID).
	TypeUploadRemoved = "upload.removed"
	// Data is shares.Stats.
	TypeShares = "shares"
	// Data is a wishlist.Entry.
	TypeWishlist = "wishlist"
)

// Event is one update. Data is marshalled to JSON for subscribers.
type Event struct {
	ID     uint64 // assigned by the bus, increasing
	Type   string
	Search uint32 // the search this event belongs to, or 0
	Data   any
}

// Payloads.

type ServerState struct {
	Connected bool   `json:"connected"`
	Username  string `json:"username"`
	Version   string `json:"version"`
}

type SearchHit struct {
	SearchID uint32           `json:"search_id"`
	Hit      search.FolderHit `json:"hit"`
}

type SearchDone struct {
	SearchID uint32       `json:"search_id"`
	Stats    search.Stats `json:"stats"`
}

type DownloadCompleted struct {
	Download transfers.View `json:"download"`
	Local    string         `json:"local"` // the file's absolute path
}

type UploadCompleted struct {
	Upload transfers.UploadView `json:"upload"`
	Local  string               `json:"local"` // the file's absolute path
}

type DownloadRemoved struct {
	ID int64 `json:"id"`
}

// Bus delivers events to subscribers without ever blocking a publisher.
type Bus struct {
	mu   sync.Mutex
	seq  uint64
	subs map[*Sub]struct{}
}

func NewBus() *Bus { return &Bus{subs: make(map[*Sub]struct{})} }

// Sub is a subscription. C is closed when the subscription ends, either
// through Unsubscribe or because the subscriber fell too far behind; a
// subscriber that sees C close should resynchronize its state.
type Sub struct {
	C       <-chan Event
	ch      chan Event
	filter  func(Event) bool
	pending []Event
	wake    chan struct{}
}

// Subscribe returns a subscription buffering up to buffer events. filter,
// if not nil, selects which events it receives.
func (b *Bus) Subscribe(buffer int, filter func(Event) bool) *Sub {
	ch := make(chan Event, buffer)
	s := &Sub{C: ch, ch: ch, filter: filter}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s
}

// SubscribeJournal buffers infrequent persistence events until consumed.
// A publisher can hold the download lock needed by the reader, so it
// cannot wait on the reader. Unsubscribe drains all accepted events.
func (b *Bus) SubscribeJournal(filter func(Event) bool) *Sub {
	ch := make(chan Event)
	s := &Sub{C: ch, ch: ch, filter: filter, wake: make(chan struct{}, 1)}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	go func() {
		defer close(ch)
		for {
			_, open := <-s.wake
			b.mu.Lock()
			pending := s.pending
			s.pending = nil
			b.mu.Unlock()
			for _, e := range pending {
				ch <- e
			}
			if !open {
				return
			}
		}
	}()
	return s
}

func (b *Bus) Unsubscribe(s *Sub) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.subs[s]; ok {
		delete(b.subs, s)
		if s.wake != nil {
			close(s.wake)
			return
		}
		close(s.ch)
	}
}

// Publish sends e to every matching subscriber. A subscriber whose buffer
// is full is dropped rather than waited for.
func (b *Bus) Publish(e Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	e.ID = b.seq
	for s := range b.subs {
		if s.filter != nil && !s.filter(e) {
			continue
		}
		if s.wake != nil {
			s.pending = append(s.pending, e)
			select {
			case s.wake <- struct{}{}:
			default:
			}
			continue
		}
		select {
		case s.ch <- e:
		default:
			delete(b.subs, s)
			close(s.ch)
		}
	}
}
