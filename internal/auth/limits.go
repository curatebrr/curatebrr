// SPDX-License-Identifier: GPL-2.0-or-later

package auth

import "net/http"

const maxPasswordWork = 2

// Sign-in and setup share these slots. A full channel refuses work rather than
// parking request goroutines while argon2id occupies memory and CPU.
func (s *service) beginPasswordWork(w http.ResponseWriter) bool {
	select {
	case s.passwordWork <- struct{}{}:
		return true
	default:
		failure(w, http.StatusTooManyRequests, "Password work busy; retry later")
		return false
	}
}

// PasswordWork bounds additional local password operations with the sign-in
// pool. Arr webhooks use their own pool in the application router.
func (s *service) PasswordWork(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !s.beginPasswordWork(w) {
			return
		}
		defer func() { <-s.passwordWork }()
		next.ServeHTTP(w, r)
	})
}
