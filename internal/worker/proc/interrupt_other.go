//go:build !windows

package proc

// InterruptMain does nothing here: only Windows needs a helper to interrupt
// a child (Options.InterruptHelper).
func InterruptMain([]string) (code int, ok bool) { return 0, false }
