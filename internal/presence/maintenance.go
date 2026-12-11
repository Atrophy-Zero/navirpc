package presence

import (
	"errors"
	"fmt"
	"slices"
)

func nextUsers(names []string, after string, limit int) []string {
	if limit <= 0 || len(names) == 0 {
		return nil
	}
	names = slices.Clone(names)
	slices.Sort(names)
	names = slices.Compact(names)
	if names[0] == "" {
		names = names[1:]
	}
	start, found := slices.BinarySearch(names, after)
	if found {
		start++
	}
	count := min(len(names), limit)
	out := make([]string, 0, count)
	for n := range count {
		out = append(out, names[(start+n)%len(names)])
	}
	return out
}

// save the cursor even on wake errors, otherwise one full lane could hog the scan
func ScanUsers(names []string, after string, limit int, withinBudget func() bool, wake func(string) error) (string, error) {
	var errs []error
	for _, user := range nextUsers(names, after, limit) {
		if !withinBudget() {
			break
		}
		after = user
		if err := wake(user); err != nil {
			errs = append(errs, fmt.Errorf("wake %q: %w", user, err))
		}
	}
	return after, errors.Join(errs...)
}

// check this producer's hint after the intent save, a pending task can start as soon as we look
func WakeCovered(status string, statusErr error) bool {
	// the running task could have read playback already
	return statusErr == nil && status == "pending"
}
