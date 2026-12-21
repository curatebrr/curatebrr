// SPDX-License-Identifier: GPL-2.0-or-later

package store

import "time"

// ApprovalScope preserves the title, original named choice and requested seasons.
type ApprovalScope struct {
	Household          bool
	PermissionRevision int64
	Source             string
	Choice             string
	Title              string
	Seasons            []int
	AllSeasons         bool
}

// ApprovalEdits keeps owner overrides and manual tags separate from rule tags.
type ApprovalEdits struct {
	OverrideConnectionID string `json:"overrideConnectionId"`
	RequestTarget
	Tags            []RequestTag `json:"tags,omitempty"`
	TagConnectionID string       `json:"tagConnectionId"`
	TagGeneration   *int64       `json:"tagGeneration,omitempty"`
}

// ApprovalDestination records the effective settings and tags the owner reviews.
type ApprovalDestination struct {
	NeedsReview  bool   `json:"needsReview"`
	ConnectionID string `json:"connectionId"`
	Generation   int64  `json:"generation"`
	RequestTarget
	Tags                []RequestTag `json:"tags,omitempty"`
	MinimumAvailability string       `json:"minimumAvailability,omitempty"`
	Managed             bool         `json:"managed"`
	Reason              string       `json:"reason"`
	Token               string       `json:"token,omitempty"`
}

// Approval tracks one decision independently of the resulting arr request.
type Approval struct {
	SubmissionID string
	Automatic    bool
	ID           string
	RequesterID  string
	Kind         string
	ExternalID   int64
	Scope        ApprovalScope
	Edits        ApprovalEdits
	Destination  ApprovalDestination
	State        string
	Revision     int64
	DecidedBy    string
	Reason       string
	RequestID    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}
