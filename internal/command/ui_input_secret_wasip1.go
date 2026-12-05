// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

//go:build wasip1

// github.com/bgentry/speakeasy needs real terminal syscalls with no
// wasm/wasip1 support, so masked secret input falls back to a plain,
// unmasked line read on this platform.

package command

import (
	"bufio"
	"os"
	"strings"
)

func readSecretLine() (string, error) {
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimRight(line, "\r\n"), err
}
