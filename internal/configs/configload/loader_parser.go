// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

// This file contains the configs.Parser wrapper methods.
// A Loader implementation should not expose its inner components but provide
// logic around it.

package configload

import (
	"fmt"
	"os"

	"github.com/hashicorp/hcl/v2"

	"github.com/opentofu/opentofu/internal/configs"
	"github.com/opentofu/opentofu/internal/configs/symlib"
)

// LoadConfigDir implements Loader
func (l *loader) LoadConfigDir(path string) (*configs.Module, hcl.Diagnostics) {
	pkgRoot, diags := l.modulePackageRoot(path)
	if diags.HasErrors() {
		return nil, diags
	}
	return l.parser.LoadConfigDir(path, pkgRoot)
}

// LoadHCLFile implements Loader
func (l *loader) LoadHCLFile(path string) (hcl.Body, hcl.Diagnostics) {
	return l.parser.LoadHCLFile(path)
}

// LoadConfigDirSelective implements Loader
func (l *loader) LoadConfigDirSelective(path string, load configs.SelectiveLoader) (*configs.Module, hcl.Diagnostics) {
	pkgRoot, diags := l.modulePackageRoot(path)
	if diags.HasErrors() {
		return nil, diags
	}
	return l.parser.LoadConfigDirSelective(path, pkgRoot, load)
}

// LoadConfigDirWithTests implements Loader
func (l *loader) LoadConfigDirWithTests(path string, testDirectory string) (*configs.Module, hcl.Diagnostics) {
	// no pkgRoot in this case because we only load tests for root modules and
	// root modules are never in a remote module package.
	return l.parser.LoadConfigDirWithTests(path, testDirectory)
}

// ForceFileSource implements Loader
func (l *loader) ForceFileSource(filename string, src []byte) {
	l.parser.ForceFileSource(filename, src)
}

// LoadSymbolsFilesInDir implements Loader
func (l *loader) LoadSymbolFilesInDir(dir string) ([]*symlib.SymbolFile, hcl.Diagnostics) {
	return l.parser.LoadSymbolFilesInDir(dir)
}

// modulePackageRoot determines whether a restricted root is needed for a given
// module directory, and if so returns it.
//
// Restricted roots are used for modules in packages that were remotely-sourced,
// and so therefore are being loaded from our cache directory for remote
// module package contents. The result should be passed to the underlying
// config parser, which will then cause it to constrain which files the module
// is able to access using the filesystem functions during "early evaluation".
//
// This function never returns warning diagnostics; any diagnostics it returns
// are always errors.
func (l *loader) modulePackageRoot(path string) (*os.Root, hcl.Diagnostics) {
	pkgRootDir := l.modules.modulePackageRoot(path)
	if pkgRootDir == "" {
		// This module does not belong to a remote package, so no containment
		// is needed here.
		return nil, nil
	}
	pkgRoot, err := os.OpenRoot(pkgRootDir)
	if err != nil {
		return nil, hcl.Diagnostics{
			{
				Severity: hcl.DiagError,
				Summary:  "Failed to open module package directory",
				Detail:   fmt.Sprintf("Cannot open module package directory %s for module installed to %s: %s.", pkgRootDir, path, err),
			},
		}
	}
	return pkgRoot, nil
}
