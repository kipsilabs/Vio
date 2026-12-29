package backup

// App-key tables' backup classifications, kept apart so credentials.go
// stays under the size ratchet. Appended after the literal entries, so
// person keys still carry before device keys and both after the sign-in
// links they settle against (see upstream credentials_app_keys.go for
// the settle machinery this fork has not yet ported).
func init() {
	secretTables = append(secretTables,
		// Short-lived sign-in secrets: a restore brings none back.
		secretTable{name: "auth_key_challenges", handling: secretLeftOut, why: "one-use app key sign-in challenges, which live two minutes"},
		secretTable{name: "auth_grant_uses", handling: secretLeftOut, why: "IDs of grants another app redeemed, kept until each grant expires"},
		secretTable{name: "auth_app_codes", handling: secretLeftOut, why: "one-time app codes, which live ten minutes"},
		secretTable{name: "auth_sign_in_links", handling: secretLeftOut, why: "one-time sign-in links, which live a day; a link used after the backup would work again"},
		secretTable{name: "node_pairings", handling: secretLeftOut, why: "Mac transcode node pairings in progress, whose secret creates a node and its key"},
		// App keys (docs/architecture/app-keys.md): the live server's row
		// wins wherever it has one for the same account; restored rows
		// stay on a full restore (restoredStay).
		secretTable{name: tableAuthPersonKeys, handling: secretCarried, why: "app person keys", carry: &carrySpec{
			key: "id", same: []string{"id", columnUserID, "public_key"}, credential: everyRow,
			owners: []string{columnUserID}, owned: ownerCarried(columnUserID), restoredStay: true,
			describe: `format('app person key %s (account %s)', r.id, r.user_id)`,
		}},
		secretTable{name: tableAuthDeviceKeys, handling: secretCarried, why: "app device keys", carry: &carrySpec{
			key: "id", same: []string{"id", columnUserID, "public_key"}, credential: everyRow,
			owners: []string{columnUserID}, owned: ownerCarried(columnUserID), restoredStay: true,
			describe: `format('app device key %s %L (account %s)', r.id, r.name, r.user_id)`,
		}},
	)
}
