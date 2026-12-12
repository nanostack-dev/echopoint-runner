package tailnet

// CheckStateDirForTest exposes the state directory check.
func CheckStateDirForTest(dir string) error { return checkStateDir(dir) }
