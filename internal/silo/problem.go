// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/curatebrr/curatebrr/internal/redact"
)

func (c *Client) responseError(method, endpoint string, status int, data []byte, retryAfter string) error {
	var problem struct {
		Detail  string `json:"detail"`
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &problem) != nil {
		problem.Detail, problem.Message = "", ""
	}
	// Silo puts the reason in "detail" or, on some routes, only in "message".
	reason := problem.Detail
	if strings.TrimSpace(reason) == "" {
		reason = problem.Message
	}
	kind := ErrResponse
	switch status {
	case 401, 403:
		kind = ErrUnauthorized
	case 404, 405:
		kind = ErrNotFound
		if method == http.MethodPost && endpoint == "/api/v2/scan" {
			kind = ErrMissingCapability
		}
	case 502, 503, 504:
		kind = ErrUnreachable
	case 400:
		if method == http.MethodPost && endpoint == "/api/v2/scan" && (problem.Detail == "Path does not exist" || problem.Message == "Path does not exist") {
			kind = ErrPathNotFound
		}
	}
	detail := reason
	profileIndependent := method == http.MethodGet && (endpoint == "/api/v2/libraries" || endpoint == "/api/v2/profiles")
	if status == http.StatusNotFound && strings.EqualFold(strings.TrimSpace(detail), "Profile not found") && !profileIndependent {
		// A missing profile must not be mistaken for a vanished catalog title.
		kind = ErrProfileNotFound
		profile := c.connection.ProfileID
		if profile == "" {
			profile = "(empty)"
		}
		detail += "; Silo profile " + profile + " not found"
	}
	if strings.TrimSpace(detail) == "" {
		detail = http.StatusText(status)
		if detail == "" {
			detail = "request failed"
		}
	}
	return &Error{Kind: kind, StatusCode: status, retryAfter: retryAfter, operation: redact.ErrorText(c.connection.URL, c.credential, method+" "+endpoint), detail: redact.ErrorText(c.connection.URL, c.credential, detail)}
}
