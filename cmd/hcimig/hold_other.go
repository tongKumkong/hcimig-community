//go:build !linux

package main

import "errors"

// Only an agent on a Linux system pauses writes, so only there a pause can
// be kept until the machine is off the network (hold.go).
func ownCards() ([]string, error) {
	return nil, errors.New("keeping the pause until the machine is off the network is for Linux only")
}

func cardsDown(cards []string) (left []string) { return cards }
