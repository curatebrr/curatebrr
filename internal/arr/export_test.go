// SPDX-License-Identifier: GPL-2.0-or-later

package arr

import "time"

// SetRequestTimeoutForTest replaces the timeout before polling starts and
// returns the previous value so external tests can check the production default.
func (s *Service) SetRequestTimeoutForTest(timeout time.Duration) time.Duration {
	previous := s.requestTimeout
	s.requestTimeout = timeout
	return previous
}
