//go:build !windows

package main

func askAwake() (func(), error) { return nil, nil }

func onBattery() bool { return false }
