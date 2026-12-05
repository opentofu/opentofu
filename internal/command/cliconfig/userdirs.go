// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

//go:build !wasip1

package cliconfig

import "github.com/apparentlymart/go-userdirs/userdirs"

// appUserDirs returns the OS-specific search directories for OpenTofu's
// own CLI configuration. See userdirs_wasip1.go for why this is split out
// by platform.
func appUserDirs() userdirs.Dirs {
	return userdirs.ForApp("OpenTofu", "OpenTofu Project", "org.opentofu")
}
