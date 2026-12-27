package main

import "syscall"

// overCard binds a connection to one network card: it goes out there, whatever the routes
// say. "": to none.
func overCard(card string) func(network, address string, c syscall.RawConn) error {
	if card == "" {
		return nil
	}
	return func(_, _ string, c syscall.RawConn) error {
		var err error
		if e := c.Control(func(fd uintptr) {
			err = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, card)
		}); e != nil {
			return e
		}
		return err
	}
}
