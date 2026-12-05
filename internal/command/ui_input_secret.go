// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

//go:build !wasip1

package command

import "github.com/bgentry/speakeasy"

func readSecretLine() (string, error) {
	return speakeasy.Ask("")
}
