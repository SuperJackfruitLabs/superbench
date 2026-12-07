package webstream

// Watching is how many viewers bench's poller on host fans out to.
func (s *Streams) Watching(host, bench string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.pollers[ref{host, bench}]; p != nil {
		return len(p.viewers)
	}
	return 0
}

// Pollers is how many benches are streamed.
func (s *Streams) Pollers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pollers)
}
