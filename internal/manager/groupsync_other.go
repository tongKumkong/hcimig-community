//go:build !darwin

package manager

import "os"

// Elsewhere fsync (FlushFileBuffers on Windows) already reaches stable
// storage, and the file system joins the files' fsyncs of one save into
// few journal commits: no barrier is needed after them.

func dataSync(f *os.File) error { return f.Sync() }

const groupBarrier = false

func barrier(string) error { return nil }
