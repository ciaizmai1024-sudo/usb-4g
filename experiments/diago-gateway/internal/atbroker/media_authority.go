package atbroker

// BindMockMedia returns a predicate tied to the current call lease. It
// performs no modem I/O, exposes no token and is unavailable on real sessions
// unless the explicit voice window enabled hardware calls. A replacement lease in the same generation cannot satisfy it.
func (h *Hub) BindMockMedia(generation string) (func() bool, error) {
	if generation == "" {
		return nil, ErrOffline
	}
	s := h.session(generation)
	if s == nil || !(s.mock || s.hwCalls) {
		return nil, ErrOffline
	}
	c := s.controller
	c.mu.Lock()
	lease := c.lease
	c.mu.Unlock()
	if lease == nil {
		return nil, ErrOffline
	}
	valid := func() bool {
		if h.ReadyGeneration() != generation {
			return false
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.lease == lease && !c.failed && !c.closed
	}
	if !valid() {
		return nil, ErrOffline
	}
	return valid, nil
}
