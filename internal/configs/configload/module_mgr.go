// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package configload

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/afero"

	"github.com/opentofu/opentofu/internal/modsdir"
)

type moduleMgr struct {
	FS afero.Afero

	// CanInstall is true for a module manager that can support installation.
	//
	// This must be set only if FS is an afero.OsFs, because the installer
	// (which uses go-getter) is not aware of the virtual filesystem
	// abstraction and will always write into the "real" filesystem.
	CanInstall bool

	// Dir is the path where descendent modules are (or will be) installed.
	Dir string

	// manifest tracks the currently-installed modules for this manager.
	//
	// The loader may read this. Only the installer may write to it, and
	// after a set of updates are completed the installer must call
	// writeModuleManifestSnapshot to persist a snapshot of the manifest
	// to disk for use on subsequent runs.
	manifest modsdir.Manifest
}

func (m *moduleMgr) manifestSnapshotPath() string {
	return filepath.Join(m.Dir, modsdir.ManifestSnapshotFilename)
}

// readModuleManifestSnapshot loads a manifest snapshot from the filesystem.
func (m *moduleMgr) readModuleManifestSnapshot() error {
	r, err := m.FS.Open(m.manifestSnapshotPath())
	if err != nil {
		if os.IsNotExist(err) {
			// We'll treat a missing file as an empty manifest
			m.manifest = make(modsdir.Manifest)
			return nil
		}
		return err
	}
	defer r.Close()

	m.manifest, err = modsdir.ReadManifestSnapshot(r)
	return err
}

// modulePackageRoot finds the package root directory for the module whose
// local directory is given in moduleDir.
//
// If this returns an empty string, the given directory does not belong to a
// module that was installed from a remote source and so it does not have any
// "package root" for the sake of this function.
//
// For modules whose local directory is inside this module manager's own
// installation directory -- which means that they belong to a package that
// was fetched from a remote source -- this returns the path to the local
// directory representing that entire package.
func (m *moduleMgr) modulePackageRoot(moduleDir string) string {
	// This currently works just by assuming that any directory under m.Dir
	// is a package root, because that's the layout used by the module
	// installer. We don't retain any additional information to do anything
	// more dynamic than this.
	relDir, err := filepath.Rel(m.Dir, moduleDir)
	if err != nil {
		// If we cannot make it relative then it's presumably in some other
		// part of the filesystem, outside of the module package cache, and
		// we therefore assume it's a locally-sourced module.
		return ""
	}
	if !filepath.IsLocal(relDir) {
		// This also represents that (syntactically) the directory is outside
		// of our root, but just happens to be on the same volume and so it
		// was possible to make it relative by including one or more ".."
		// segments at the start.
		return ""
	}

	// If we get here then, due to our layout convention for the module package
	// cache directory, the first segment of relDir refers to the package root.
	//
	// It's okay to rely purely on path syntax here because we expect the
	// module installer to disallow a module package to include a symlink to
	// anywhere outside of its root, and so any symlinks that are present
	// must refer to another location in the same package.
	//
	// We intentionally don't actually access the filesystem here because
	// m.FS might be the virtual snapshot implementation which implements a
	// sparse filesystem that has some unusual behaviors.
	firstSep := strings.IndexRune(relDir, filepath.Separator)
	if firstSep == -1 {
		firstSep = len(relDir) // the entire string is the first segment
	}
	pkgDir := filepath.Clean(relDir[:firstSep])
	if pkgDir == "" || pkgDir == "." {
		return "" // if, for some reason, moduleDir exactly matches m.Dir
	}
	return filepath.Join(m.Dir, pkgDir)
}
