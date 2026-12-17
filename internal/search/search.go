// Package search runs outgoing searches and turns the responses into
// ranked, filterable folder hits.
package search

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kiesxoxo/slskdpp/internal/protocol"
)

// Network is the part of the client a search needs.
type Network interface {
	NewToken() uint32
	Search(token uint32, query string) error
}

type Options struct {
	// Window is how long a search accepts responses.
	Window time.Duration
	// TTL is how long a search is kept after it starts.
	TTL time.Duration
	// MaxSearches caps how many searches are kept; the oldest go first.
	MaxSearches int
	// MaxResponses caps how many users' responses one search accepts.
	MaxResponses int
	// MaxFiles caps how many files one search keeps.
	MaxFiles int
	// OnHit is called, outside any lock, for each folder hit a response
	// adds. It must not block.
	OnHit func(s *Search, h FolderHit)
	// OnDone is called once when a search stops accepting responses,
	// because its window closed or it was stopped. It must not block.
	OnDone func(s *Search)
}

func (o *Options) defaults() {
	if o.Window <= 0 {
		o.Window = 2 * time.Minute
	}
	if o.TTL <= 0 {
		o.TTL = 30 * time.Minute
	}
	o.TTL = max(o.TTL, o.Window)
	if o.MaxSearches <= 0 {
		o.MaxSearches = 50
	}
	if o.MaxResponses <= 0 {
		o.MaxResponses = 2000
	}
	if o.MaxFiles <= 0 {
		o.MaxFiles = 50000
	}
	if o.OnHit == nil {
		o.OnHit = func(*Search, FolderHit) {}
	}
	if o.OnDone == nil {
		o.OnDone = func(*Search) {}
	}
}

// Manager tracks searches by token and routes responses to them.
type Manager struct {
	net  Network
	opts Options
	now  func() time.Time

	mu       sync.Mutex
	searches map[uint32]*Search
}

func NewManager(net Network, opts Options) *Manager {
	opts.defaults()
	return &Manager{net: net, opts: opts, now: time.Now, searches: make(map[uint32]*Search)}
}

// Start sends a search to the network.
func (m *Manager) Start(query string) (*Search, error) { return m.start(query, false, false, 0) }

// StartBackground sends a search that List leaves out, for searches the
// user did not ask for, such as looking for another source of a file.
func (m *Manager) StartBackground(query string) (*Search, error) {
	return m.start(query, true, false, 0)
}

// WishlistNetwork is implemented by networks that can send wishlist
// searches, which the server rate-limits separately.
type WishlistNetwork interface {
	WishlistSearch(token uint32, query string) error
}

// StartWishlist sends a background search as a wishlist search when the
// network supports it.
func (m *Manager) StartWishlist(query string) (*Search, error) { return m.start(query, true, true, 0) }

// StartIdle ends a compatibility search after a period without new responses.
func (m *Manager) StartIdle(query string, idle time.Duration) (*Search, error) {
	return m.start(query, false, false, idle)
}

func (m *Manager) start(query string, background, wishlist bool, idle time.Duration) (*Search, error) {
	query = strings.Join(strings.Fields(query), " ")
	if query == "" {
		return nil, errors.New("search: empty query")
	}
	now := m.now()
	s := &Search{
		ID:         m.net.NewToken(),
		Query:      query,
		Background: background,
		Started:    now,
		idle:       idle,
		deadline:   now.Add(m.opts.Window),
		terms:      queryTerms(query),
		now:        m.now,
		hits:       make(map[hitKey]*FolderHit),
		users:      make(map[string]struct{}),
		maxResp:    m.opts.MaxResponses,
		maxFiles:   m.opts.MaxFiles,
	}
	if idle > 0 {
		s.deadline = now.Add(idle)

	}
	s.onDone = func() { m.opts.OnDone(s) }
	var evicted []*Search
	m.mu.Lock()
	m.expireLocked(now)
	for len(m.searches) >= m.opts.MaxSearches {
		oldest := slices.MinFunc(m.listLocked(), func(a, b *Search) int { return a.Started.Compare(b.Started) })
		delete(m.searches, oldest.ID)
		evicted = append(evicted, oldest)
	}
	m.searches[s.ID] = s
	m.mu.Unlock()
	for _, old := range evicted {
		old.Stop()
	}
	send := m.net.Search
	if wn, ok := m.net.(WishlistNetwork); ok && wishlist {
		send = wn.WishlistSearch
	}
	if err := send(s.ID, query); err != nil {
		m.Remove(s.ID)
		return nil, err
	}
	s.mu.Lock()
	if !s.stopped {
		s.timer = time.AfterFunc(s.deadline.Sub(s.now()), s.expire)
	}
	s.mu.Unlock()
	return s, nil
}

func (m *Manager) Get(id uint32) (*Search, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireLocked(m.now())
	s, ok := m.searches[id]
	return s, ok
}

// List returns the kept searches, newest first, leaving out background
// ones.
func (m *Manager) List() []*Search {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireLocked(m.now())
	out := slices.DeleteFunc(m.listLocked(), func(s *Search) bool { return s.Background })
	slices.SortFunc(out, func(a, b *Search) int {
		return cmp.Or(b.Started.Compare(a.Started), cmp.Compare(b.ID, a.ID))
	})
	return out
}

// Remove stops a search and forgets it.
func (m *Manager) Remove(id uint32) {
	m.mu.Lock()
	s := m.searches[id]
	delete(m.searches, id)
	m.mu.Unlock()
	if s != nil {
		s.Stop()
	}
}

// HandleResponse adds a peer's search response to the search it answers.
// username is who sent it on the wire, which wins over the name inside.
func (m *Manager) HandleResponse(username string, r protocol.FileSearchResponse) {
	m.mu.Lock()
	s := m.searches[r.Token]
	m.mu.Unlock()
	if s == nil {
		return
	}
	for _, h := range s.add(username, r) {
		m.opts.OnHit(s, h)
	}
}

func (m *Manager) listLocked() []*Search {
	out := make([]*Search, 0, len(m.searches))
	for _, s := range m.searches {
		out = append(out, s)
	}
	return out
}

func (m *Manager) expireLocked(now time.Time) {
	for id, s := range m.searches {
		if now.Sub(s.Started) > m.opts.TTL {
			delete(m.searches, id)
		}
	}
}

// Search is one outgoing search and the folder hits collected so far.
type Search struct {
	ID      uint32
	Query   string
	Started time.Time

	Background bool // started by slskdpp itself, not listed

	terms    []string
	now      func() time.Time
	maxResp  int
	maxFiles int
	onDone   func()
	timer    *time.Timer
	doneOnce sync.Once

	mu                  sync.Mutex
	stopped             bool
	idle                time.Duration
	deadline, cancelled time.Time
	hits                map[hitKey]*FolderHit
	users               map[string]struct{}
	files               int
}

type hitKey struct{ user, folder string }

type Stats struct {
	Responses int  `json:"responses"`
	Files     int  `json:"files"`
	Folders   int  `json:"folders"`
	Active    bool `json:"active"`
}

func (s *Search) Deadline() time.Time { s.mu.Lock(); defer s.mu.Unlock(); return s.deadline }

func (s *Search) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{
		Responses: len(s.users),
		Files:     s.files,
		Folders:   len(s.hits),
		Active:    s.activeLocked(),
	}
}

// Stop makes the search ignore further responses.
func (s *Search) Stop() {
	s.mu.Lock()
	if s.activeLocked() {
		s.cancelled = s.now()
	}
	s.stopped = true
	t := s.timer
	s.mu.Unlock()
	s.doneOnce.Do(func() {
		if t != nil {
			t.Stop()
		}
		if s.onDone != nil {
			s.onDone()
		}
	})
}

func (s *Search) activeLocked() bool { return !s.stopped && s.now().Before(s.deadline) }

func (s *Search) expire() {
	s.mu.Lock()
	if !s.stopped && s.idle > 0 && s.activeLocked() {
		s.timer.Reset(s.deadline.Sub(s.now()))
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	s.Stop()
}

// End reports the terminal timestamp and whether the caller stopped the search.
func (s *Search) End() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.cancelled.IsZero() {
		return s.cancelled, true
	}
	if s.activeLocked() {
		return time.Time{}, false
	}
	return s.deadline, false
}

// Hits returns the folder hits that pass f, best first.
func (s *Search) Hits(f Filter) []FolderHit {
	s.mu.Lock()
	out := make([]FolderHit, 0, len(s.hits))
	for _, h := range s.hits {
		if f.match(h) {
			out = append(out, *h)
		}
	}
	s.mu.Unlock()
	rank(out)
	return out
}

// Albums returns the hits that pass f, deduped across users, best first.
func (s *Search) Albums(f Filter) []Album { return groupAlbums(s.Hits(f)) }

// add records one user's response and returns the folder hits it created.
func (s *Search) add(username string, r protocol.FileSearchResponse) []FolderHit {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.activeLocked() || len(s.users) >= s.maxResp {
		return nil
	}
	// One response per user; repeats would only duplicate files.
	if _, dup := s.users[username]; dup {
		return nil
	}
	s.users[username] = struct{}{}
	if s.idle > 0 {
		s.deadline = s.now().Add(s.idle)
	}

	var touched []*FolderHit
	for _, pf := range r.Files {
		if s.files >= s.maxFiles {
			break
		}
		f := ConvertFile(pf)
		folder, _ := splitPath(f.Path)
		k := hitKey{username, folder}
		h := s.hits[k]
		if h == nil {
			_, name := splitPath(folder)
			h = &FolderHit{User: username, Folder: folder, Name: name}
			s.hits[k] = h
			touched = append(touched, h)
		}
		h.Files = append(h.Files, f)
		s.files++
	}
	out := make([]FolderHit, len(touched))
	for i, h := range touched {
		summarize(h, r, s.terms)
		out[i] = *h
	}
	return out
}
