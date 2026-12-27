//go:build go1.18
// +build go1.18

package main

import (
	"strings"

	"hcimig/internal/signedin"
	"hcimig/internal/sockets"
)

// deskNow: which of these programs run, and how many people are signed in.
func deskNow(want []string) *deskWord {
	who, _ := signedin.Now()
	w := &deskWord{People: who.People, Runs: []string{}}
	here := map[string]bool{}
	for _, p := range sockets.Processes() {
		here[strings.ToLower(p.Name)] = true
	}
	for _, n := range want {
		if here[strings.ToLower(n)] {
			w.Runs = append(w.Runs, n)
		}
	}
	return w
}
