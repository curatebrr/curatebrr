// SPDX-License-Identifier: GPL-2.0-or-later

package mediasession

import (
	"slices"
	"strings"
)

// User is a server profile and its access policy.
type User struct {
	ID, ServerID, Name string
	Policy             struct {
		IsAdministrator, EnableAllFolders *bool
		EnableRemoteControlOfOtherUsers   bool
		EnabledFolders                    []string
	}
}

// Complete reports whether the server returned every access decision.
func (u User) Complete() bool {
	p := u.Policy
	return p.IsAdministrator != nil && p.EnableAllFolders != nil && (*p.EnableAllFolders || p.EnabledFolders != nil)
}

// Restricted reports a non-administrator limited to named libraries, the only
// access accepted from a credential curatebrr did not create.
func (u User) Restricted() bool {
	return u.Complete() && !*u.Policy.IsAdministrator && !*u.Policy.EnableAllFolders
}

// Administrator requires a complete policy.
func (u User) Administrator() bool { return *u.Policy.IsAdministrator }

// Permits checks a library folder against a complete policy.
func (u User) Permits(folder string) bool {
	return *u.Policy.EnableAllFolders || slices.ContainsFunc(u.Policy.EnabledFolders, func(id string) bool { return strings.EqualFold(id, folder) })
}

// Account is the profile a connection signs in as. Everyone means the server
// also shows it the sessions of every other profile.
type Account struct {
	ID, Name      string
	Administrator bool
	Everyone      bool
}

// Device identifies one profile's client on an installation.
type Device struct{ User, ID string }

// Device returns the profile and client that own this session.
func (s Session) Device() Device { return Device{strings.ToLower(s.UserID), s.DeviceID} }
