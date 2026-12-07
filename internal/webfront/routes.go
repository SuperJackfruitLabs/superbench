package webfront

// Reads across hosts (decisions 1 and 2): the merged bench list and the
// search behind /k/<key>. Each host's inventory is read for the viewer in
// full (at most maxInventoryPages pages), all hosts at once, so a host that
// cannot be reached costs one timeout per page load at most. A host that
// cannot be read (a door error, a refused session, a refusal or a reply
// off the contract) is listed unreachable and nothing else about it is
// shown. So is a host that needs a token the front can no longer give,
// while another host was read: one host never turns the whole list into a
// sign-in (webserver.ErrSomeSignInAgain). Each host decides what the
// viewer sees there.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webdoor"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

// maxInventoryPages bounds one host's inventory read, as bench-web bounds
// a standalone host's (100 benches a page).
const maxInventoryPages = 20

// maxMergedReads bounds the merged reads (a list or a search, each reading
// every host at once) in flight across the front. A viewer has at most one
// in flight, which its concurrent requests share, so no viewer can fill
// the hosts' doors for the others.
const maxMergedReads = 8

// flight is one merged read for a viewer, shared by every request waiting
// for it; the last to leave cancels it.
type flight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	lists   []hostList
	err     error
}

var _ webserver.Front = (*Sessions)(nil)

// Server is bench-web's config for c: the workspace's listener and public
// URL, and the front's sessions over a pool of pinned connections to the
// hosts' doors. The activation file is not read.
func (c Config) Server() webserver.Config {
	hosts := make([]webdoor.Host, len(c.Hosts))
	for i, h := range c.Hosts {
		hosts[i] = h.Host
	}
	return webserver.Config{Switches: activation.Switches{Web: true, WebAddress: c.Listen, WebPublicURL: c.PublicURL},
		Relay: NewSessions(c, webdoor.New(c.Signer, hosts, nil), time.Now)}
}

// Known reports whether name is one of the workspace's hosts.
func (s *Sessions) Known(name string) bool {
	_, ok := s.byName[name]
	return ok
}

// hostList is one host's inventory for a viewer: each bench as the host
// sent it, with its key.
type hostList struct {
	ok         bool // false: unreachable
	keys       []string
	items      []json.RawMessage
	observedAt time.Time
}

// inventories is the viewer's merged read in flight, else a new one that
// waits for a free slot among maxMergedReads.
func (s *Sessions) inventories(ctx context.Context, handle string) ([]hostList, error) {
	s.flightMu.Lock()
	f := s.flights[handle]
	if f == nil {
		fctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		f = &flight{done: make(chan struct{}), cancel: cancel}
		s.flights[handle] = f
		go s.fly(fctx, handle, f)
	}
	f.waiters++
	s.flightMu.Unlock()
	select {
	case <-f.done:
		return f.lists, f.err
	case <-ctx.Done():
		s.flightMu.Lock()
		if f.waiters--; f.waiters == 0 && s.flights[handle] == f {
			delete(s.flights, handle)
			f.cancel()
		}
		s.flightMu.Unlock()
		return nil, ctx.Err()
	}
}

// fly runs f once a merged read may start, then hands its result to every
// request waiting for it.
func (s *Sessions) fly(ctx context.Context, handle string, f *flight) {
	defer f.cancel()
	select {
	case s.reads <- struct{}{}:
		f.lists, f.err = s.readAll(ctx, handle)
		<-s.reads
	case <-ctx.Done():
		f.err = ctx.Err()
	}
	s.flightMu.Lock()
	if s.flights[handle] == f {
		delete(s.flights, handle)
	}
	s.flightMu.Unlock()
	close(f.done)
}

// readAll reads every host's inventory for the viewer at once, in
// config order. A host needing a token the front cannot give is listed
// unreadable with webserver.ErrSomeSignInAgain when another host was read,
// else the read is webserver.ErrSignInAgain.
func (s *Sessions) readAll(ctx context.Context, handle string) ([]hostList, error) {
	out := make([]hostList, len(s.hosts))
	errs := make([]error, len(s.hosts))
	var wg sync.WaitGroup
	for i, h := range s.hosts {
		wg.Go(func() { out[i], errs[i] = s.inventory(ctx, handle, h.Name) })
	}
	wg.Wait()
	need, read := false, false
	for i, err := range errs {
		need = need || errors.Is(err, webserver.ErrSignInAgain)
		read = read || out[i].ok
	}
	switch {
	case need && read:
		return out, webserver.ErrSomeSignInAgain
	case need:
		return nil, webserver.ErrSignInAgain
	}
	return out, nil
}

// inventory pages host's inventory for the viewer to its end.
func (s *Sessions) inventory(ctx context.Context, handle, host string) (hostList, error) {
	var l hostList
	o := webproto.Observation{Operation: webproto.OpInventory}
	for range maxInventoryPages {
		raw, err := json.Marshal(o)
		if err != nil {
			return hostList{}, nil
		}
		r, err := s.observe(ctx, handle, host, pathObserve, raw)
		if errors.Is(err, webserver.ErrSignInAgain) {
			return hostList{}, err
		}
		if err != nil {
			if ctx.Err() == nil {
				s.note(host, unreachable(err))
			}
			return hostList{}, nil
		}
		got, err := webproto.ParseReply(r.Body, r.Status, o)
		var page struct {
			Result struct {
				Items []json.RawMessage `json:"items"`
			} `json:"result"`
		}
		if err == nil {
			err = json.Unmarshal(r.Body, &page)
		}
		list, ok := got.Result.(*webproto.InventoryResult)
		if err != nil || !ok || len(list.Items) != len(page.Result.Items) {
			s.note(host, "inventory refused or off the contract")
			return hostList{}, nil
		}
		if l.observedAt.IsZero() {
			l.observedAt = got.ObservedAt.Time
		}
		for i, item := range list.Items {
			l.keys, l.items = append(l.keys, item.Key), append(l.items, page.Result.Items[i])
		}
		if list.Complete || list.NextCursor == "" {
			break
		}
		o.Cursor, o.Snapshot = list.NextCursor, got.Snapshot
	}
	l.ok = true
	s.note(host, "")
	return l, nil
}

// note records whether host could be read ("" readable, else why not) and
// logs it when that changes, not once per viewer and page load.
func (s *Sessions) note(host, why string) {
	s.healthMu.Lock()
	changed := s.health[host] != why
	s.health[host] = why
	s.healthMu.Unlock()
	if changed && why != "" {
		log.Printf("bench-web: host %s: %s", host, why)
	}
}

// unreachable names a host's failure by its class only.
func unreachable(err error) string {
	switch {
	case errors.Is(err, webdoor.ErrHostKey):
		return "host key does not match its pin"
	case errors.Is(err, ErrHostRefused):
		return "refused the session"
	}
	return "unreachable"
}

// Find is the first host, in config order, whose inventory for the viewer
// holds key; "" when none does or none could be read, with the hosts'
// need of a sign-in when no host read holds key.
func (s *Sessions) Find(ctx context.Context, handle, key string) (string, error) {
	lists, err := s.inventories(ctx, handle)
	for i, l := range lists {
		for _, k := range l.keys {
			if k == key {
				return s.hosts[i].Name, nil
			}
		}
	}
	return "", err
}

// Row is one bench of the merged list: the host it is on and the bench as
// that host's inventory sent it.
type Row struct {
	Host  string          `json:"host"`
	Bench json.RawMessage `json:"bench"`
}

// Merged is the reply to /api/benches in workspace mode: the benches of
// every host the viewer could be read on, in config order and then each
// host's own order, and the hosts that could not be read. ObservedAt is
// the earliest host's observation time, absent when no host was read.
type Merged struct {
	Benches     []Row    `json:"benches"`
	Unreachable []string `json:"unreachable"`
	ObservedAt  string   `json:"observed_at,omitempty"`
}

// Benches is the merged bench list for the viewer (Merged, as JSON); with
// webserver.ErrSomeSignInAgain the hosts that need a sign-in are listed
// unreachable.
func (s *Sessions) Benches(ctx context.Context, handle string) ([]byte, error) {
	lists, err := s.inventories(ctx, handle)
	if lists == nil {
		return nil, err
	}
	m := Merged{Benches: []Row{}, Unreachable: []string{}}
	var at time.Time
	for i, l := range lists {
		name := s.hosts[i].Name
		if !l.ok {
			m.Unreachable = append(m.Unreachable, name)
			continue
		}
		for _, item := range l.items {
			m.Benches = append(m.Benches, Row{Host: name, Bench: item})
		}
		if at.IsZero() || l.observedAt.Before(at) {
			at = l.observedAt
		}
	}
	if !at.IsZero() {
		m.ObservedAt = webproto.Stamp(at)
	}
	raw, merr := json.Marshal(m)
	if merr != nil {
		return nil, merr
	}
	return raw, err
}
