package trace

import (
	"os"
	"sync/atomic"
)

var std atomic.Value // *Logger

// Default returns the process-wide logger (stderr only until SetDefault).
func Default() *Logger {
	if l, ok := std.Load().(*Logger); ok && l != nil {
		return l
	}
	l := New(Options{Stderr: os.Stderr})
	std.CompareAndSwap(nil, l)
	return std.Load().(*Logger)
}

// SetDefault replaces the process-wide logger.
func SetDefault(l *Logger) { std.Store(l) }
