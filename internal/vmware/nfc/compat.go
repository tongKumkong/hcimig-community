// Copyright 2026 Andrija Panic and the OpenVDDK contributors
// SPDX-License-Identifier: Apache-2.0
//
// Taken from OpenVDDK 0.7.6 (https://github.com/openvddk/openvddk, internal/nfc),
// changed by hcimig: builds with Go 1.20 (no min, clear, slices; no
// golang.org/x/sys: the full TLS cipher list is always offered).

package nfc

import (
	"crypto/tls"
	"fmt"
)

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func minU32(a, b uint32) uint32 {
	if a < b {
		return a
	}
	return b
}

// aesHardware: OpenVDDK asks golang.org/x/sys/cpu whether the CPU has AES
// instructions and, when it has none, offers AES-128-GCM alone first. hcimig
// does not carry that module: it always offers Go's full list, which every
// host tested accepts (OpenVDDK falls back to it too).
var aesHardware = true

// AESHardware reports whether reads are expected to decrypt quickly.
func AESHardware() bool { return aesHardware }

// aes128Suites: the AES-128-GCM offer (kept for the tests of the fallback).
var aes128Suites = []uint16{
	tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
}

// tlsVersionName: tls.VersionName came with Go 1.21.
func tlsVersionName(v uint16) string {
	switch v {
	case tls.VersionTLS10:
		return "TLS 1.0"
	case tls.VersionTLS11:
		return "TLS 1.1"
	case tls.VersionTLS12:
		return "TLS 1.2"
	case tls.VersionTLS13:
		return "TLS 1.3"
	}
	return fmt.Sprintf("0x%04X", v)
}
