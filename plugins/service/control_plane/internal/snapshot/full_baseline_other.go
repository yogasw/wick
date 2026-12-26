//go:build !linux

package snapshot

func lockBaselineDirectory(string) (baselineDirectoryLock, error) { return nil, ErrBaselineQuota }
func baselineResourceBudget(string, string, int64, int64, int64, int64) error {
	return ErrBaselineQuota
}
