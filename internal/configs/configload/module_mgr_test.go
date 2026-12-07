// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package configload

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestModuleMgrModulePackageRoot(t *testing.T) {
	dir := t.TempDir()
	otherDir := t.TempDir()
	moduleCacheDir := filepath.Join(dir, "module-cache")
	mgr := &moduleMgr{
		Dir: moduleCacheDir,
	}
	// It doesn't really matter what this returns as long as it isn't
	// something under one of the temporary directories we created,
	// and it being in there would be very strange.
	homeDir, err := os.UserHomeDir()
	if err != nil {
		// We'll just use a hard-coded placeholder then, since the main point
		// here is just to have a path that's completely unrelated to either
		// of our temporary directories.
		if runtime.GOOS == "windows" {
			homeDir = "c:\\Users\\Whatever\\Blah"
		} else {
			homeDir = "/home/whatever/blah"
		}
	}
	t.Logf("fake module package cache directory is %s", mgr.Dir)

	tests := map[string]struct {
		ModuleDir      string
		WantPackageDir string
	}{
		"valid module package root": {
			ModuleDir:      filepath.Join(moduleCacheDir, "foo"),
			WantPackageDir: filepath.Join(moduleCacheDir, "foo"),
		},
		"valid module package subdir": {
			ModuleDir:      filepath.Join(moduleCacheDir, "foo", "bar"),
			WantPackageDir: filepath.Join(moduleCacheDir, "foo"),
		},
		"valid module package sub-subdir": {
			ModuleDir:      filepath.Join(moduleCacheDir, "foo", "bar", "baz"),
			WantPackageDir: filepath.Join(moduleCacheDir, "foo"),
		},
		"module adjacent to the cache directory": {
			ModuleDir:      dir,
			WantPackageDir: "",
		},
		"module outside of the cache directory": {
			ModuleDir:      otherDir,
			WantPackageDir: "",
		},
		"directory outside of the cache directory that doesn't exist": {
			ModuleDir:      filepath.Join(otherDir, "foo"),
			WantPackageDir: "",
		},
		"something relative to the current user's home directory": {
			ModuleDir:      homeDir,
			WantPackageDir: "",
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got := mgr.modulePackageRoot(test.ModuleDir)
			want := test.WantPackageDir
			if got != want {
				t.Errorf("wrong result\ninput: %s\ngot:   %s\nwant:  %s", test.ModuleDir, got, want)
			}
		})
	}
}
