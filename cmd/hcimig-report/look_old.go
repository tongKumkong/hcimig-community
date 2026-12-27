//go:build !go1.18
// +build !go1.18

package main

// lookMain: the program for Vista and Server 2008 is built with a Go release that
// cannot compile it. No agent runs on those, so what they served is not known either.
func lookMain(dir, log string) int { return notSent }
