package selector

// SetAnalyzeWorkers caps the analysis worker count for a test and returns the function restoring the default.
func SetAnalyzeWorkers(n int) (restore func()) {
	old := maxAnalyzeWorkers
	maxAnalyzeWorkers = n
	return func() { maxAnalyzeWorkers = old }
}
