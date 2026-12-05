// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

//go:build wasip1

package cliconfig

import "github.com/apparentlymart/go-userdirs/userdirs"

// appUserDirs returns an empty Dirs on wasip1: github.com/apparentlymart/
// go-userdirs has no implementation for this GOOS and panics rather than
// returning an error (see userdirs.ForApp). The only uses of its result
// here range over ConfigDirs and call DataSearchPaths, both of which are
// safe on a zero-value Dirs; this just means no OS-specific search
// directories are consulted on this platform.
func appUserDirs() userdirs.Dirs {
	return userdirs.Dirs{}
}
