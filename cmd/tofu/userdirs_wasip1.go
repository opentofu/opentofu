// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

//go:build wasip1

package main

import "github.com/apparentlymart/go-userdirs/userdirs"

// legacyTerraformUserDirs returns an empty Dirs on wasip1: see
// internal/command/cliconfig/userdirs_wasip1.go for why.
func legacyTerraformUserDirs() userdirs.Dirs {
	return userdirs.Dirs{}
}
