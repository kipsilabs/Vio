package handlers

import "fmt"

// withLoginSessionFilter limits a live-session read to the attempts one login
// session started; attempts with no recorded login session are left out.
func withLoginSessionFilter(args []any, predicates []string, loginSessionID string) ([]any, []string) {
	if loginSessionID == "" {
		return args, predicates
	}
	args = append(args, loginSessionID)
	predicates = append(predicates, fmt.Sprintf(`EXISTS (SELECT 1 FROM playback_v3_attempts a
		WHERE a.user_id = s.user_id AND a.session_id::text = s.session_id AND a.login_session_id = $%d)`, len(args)))
	return args, predicates
}
