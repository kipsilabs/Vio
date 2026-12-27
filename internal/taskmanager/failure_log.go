package taskmanager

import "time"

// failureLogInterval spaces the log lines of a task that keeps failing with
// the same error. Some tasks run every few seconds.
const failureLogInterval = 15 * time.Minute

// taskFailure is one task ending in one status with one error text. The status
// keeps a canceled run from silencing a later failure with the same text.
type taskFailure struct{ key, status, message string }
