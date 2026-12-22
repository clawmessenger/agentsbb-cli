package auth

import (
	"errors"
	"strings"
)

const TemporarilyDisabledUserError = "account disabled"

var ErrTemporarilyDisabledUser = errors.New(TemporarilyDisabledUserError)

// Temporary emergency denylist. Remove this once account suspension is
// persisted and enforced from the user model.
var temporarilyDisabledUserIDs = map[string]struct{}{
	"514492f7-b30f-4147-bd33-c0e8ce5d6d4f": {},
	"1d542296-17c6-484a-9914-dcee589be116": {},
}

var temporarilyDisabledUserEmails = map[string]struct{}{
	"pdzzer68@embassybase.com": {},
	"gtwtrox@mowan666.com":     {},
}

// kf: Pluggable data sources for account suspension (self-hosted admin
// console persists disabled users in its own table). Nil (the default)
// keeps IsTemporarilyDisabledUser* behavior identical to the built-in
// emergency denylist above; the built-in map keeps working either way.
var (
	customDisabledUserLookupID    func(string) bool
	customDisabledUserLookupEmail func(string) bool
)

// SetDisabledUserLookups registers dynamic disabled-user lookups. Pass
// nil, nil to unregister and return to the built-in denylist only.
func SetDisabledUserLookups(byID, byEmail func(string) bool) {
	customDisabledUserLookupID = byID
	customDisabledUserLookupEmail = byEmail
}

func IsTemporarilyDisabledUser(userID, email string) bool {
	return IsTemporarilyDisabledUserID(userID) || IsTemporarilyDisabledUserEmail(email)
}

func IsTemporarilyDisabledUserID(userID string) bool {
	userID = strings.ToLower(strings.TrimSpace(userID))
	if userID == "" {
		return false
	}
	if _, ok := temporarilyDisabledUserIDs[userID]; ok {
		return true
	}
	return customDisabledUserLookupID != nil && customDisabledUserLookupID(userID)
}

func IsTemporarilyDisabledUserEmail(email string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return false
	}
	if _, ok := temporarilyDisabledUserEmails[email]; ok {
		return true
	}
	return customDisabledUserLookupEmail != nil && customDisabledUserLookupEmail(email)
}
