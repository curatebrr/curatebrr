// SPDX-License-Identifier: GPL-2.0-or-later

package store

// UIChanges broadcasts committed changes independently of the dispatcher's
// single-consumer wake channel. Slow clients coalesce changes and reread state.
func (s *Store) UIChanges() <-chan struct{} {
	s.uiMu.Lock()
	defer s.uiMu.Unlock()
	if s.uiChange == nil {
		s.uiChange = make(chan struct{})
	}
	return s.uiChange
}

func (s *Store) NotifyUI() {
	s.uiMu.Lock()
	defer s.uiMu.Unlock()
	if s.uiChange != nil {
		close(s.uiChange)
	}
	s.uiChange = make(chan struct{})
}
