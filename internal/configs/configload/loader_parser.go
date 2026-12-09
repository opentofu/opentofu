// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package configload

import (
	"github.com/hashicorp/hcl/v2"

	"github.com/opentofu/opentofu/internal/configs"
)

// LoadConfigDir is a thin wrapper around calling the method of the same name on
// the underlying [configs.Parser], which encapsulates the work of deciding what
// to use as the pkgRoot argument.
func (l *Loader) LoadConfigDir(path string, call configs.StaticModuleCall) (*configs.Module, hcl.Diagnostics) {
	pkgRoot, diags := l.modulePackageRoot(path)
	if diags.HasErrors() {
		return nil, diags
	}
	return l.Parser().LoadConfigDir(path, pkgRoot, call)
}

// LoadConfigDirSelective is a thin wrapper around calling the method of the
// same name on the underlying [configs.Parser], which encapsulates the work of
// deciding what to use as the pkgRoot argument.
func (l *Loader) LoadConfigDirSelective(path string, call configs.StaticModuleCall, load configs.SelectiveLoader) (*configs.Module, hcl.Diagnostics) {
	pkgRoot, diags := l.modulePackageRoot(path)
	if diags.HasErrors() {
		return nil, diags
	}
	return l.Parser().LoadConfigDirSelective(path, pkgRoot, call, load)
}

// LoadConfigDirUneval is a thin wrapper around calling the method of the
// same name on the underlying [configs.Parser], which encapsulates the work of
// deciding what to use as the pkgRoot argument.
func (l *Loader) LoadConfigDirUneval(path string, load configs.SelectiveLoader) (*configs.Module, hcl.Diagnostics) {
	pkgRoot, diags := l.modulePackageRoot(path)
	if diags.HasErrors() {
		return nil, diags
	}
	return l.Parser().LoadConfigDirUneval(path, pkgRoot, load)
}
