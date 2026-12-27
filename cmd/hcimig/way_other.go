//go:build !linux

package main

import (
	"errors"
	"syscall"
)

func overCard(card string) func(network, address string, c syscall.RawConn) error {
	if card == "" {
		return nil
	}
	return func(string, string, syscall.RawConn) error { return errors.New("only the boot image does that") }
}
