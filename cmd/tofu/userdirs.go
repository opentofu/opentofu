// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

//go:build !wasip1

package main

import "github.com/apparentlymart/go-userdirs/userdirs"

// legacyTerraformUserDirs returns the OS-specific search directories
// under the legacy Terraform naming, consulted for backward compatibility
// when searching for locally-installed provider plugins. See
// userdirs_wasip1.go for why this is split out by platform.
func legacyTerraformUserDirs() userdirs.Dirs {
	return userdirs.ForApp("Terraform", "HashiCorp", "io.terraform")
}
