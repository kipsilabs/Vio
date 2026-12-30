package auth

import (
	"slices"
	"unicode/utf8"
)

// V1APIKeyScopeCatalog is the frozen /api/v1 catalog: the alpha surface only
// ever accepted the two scopes below. It is kept for the retained fork routes;
// /api/v2 uses APIKeyScopeCatalog.
func V1APIKeyScopeCatalog() []APIKeyScope {
	return []APIKeyScope{{Name: ScopeAdminUsers, Description: "Manage user accounts: create, list, read, update, and delete users and read their profiles. Cannot create or modify admin accounts."}, {Name: ScopeAdminAccessGroupsRead, Description: "Read access groups and their policies."}}
}

// NormalizeV1APIKeyScopes validates a scope list against the frozen /api/v1
// catalog.
func NormalizeV1APIKeyScopes(scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		return []string{}, nil
	}
	valid := []string{ScopeAdminUsers, ScopeAdminAccessGroupsRead}
	out := []string{}
	for _, s := range scopes {
		if !slices.Contains(valid, s) {
			return nil, &UnknownAPIKeyScopeError{Scope: s}
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out, nil
}

// ValidateNewPassword applies the credential floor every password meets.
func ValidateNewPassword(password string) error {
	if utf8.RuneCountInString(password) < MinimumPasswordLength {
		return ErrPasswordTooShort
	}
	if len(password) > MaximumPasswordBytes {
		return ErrPasswordTooLong
	}
	return nil
}
