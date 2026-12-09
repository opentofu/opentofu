// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package e2etest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opentofu/opentofu/internal/e2e"
)

// The tests in this file are covering the security rule that filesystem
// functions used in early-eval contexts are not allowed to refer to anything
// outside of the remote package that a module belongs to, which therefore
// prevents attacks such as loading the content of an arbitrary file into
// the source address of a remote module and thus sending that data to a
// remote server.
//
// We test this out here as an end-to-end test to make sure that it gets
// enforced regardless of how OpenTofu's internals are refactored in future,
// since the implementation relies on cooperation between multiple different
// subsystems to achieve the correct result.
//
// However, these tests don't aim to be exhaustive covering all of the
// filesystem functions separately: they generally just test the "file" function
// and assume that all of the others will follow the same constraints. The
// packages that implement those functions have their own tests that each of
// them responds as expected whenever a package root constraint is present, and
// so here we just focus on proving that a package root constraint _is_ present
// in the situations where it ought to be.

func TestEarlyFileInRoot(t *testing.T) {
	t.Parallel()

	fixturePath := filepath.Join("testdata", "early-file-in-root")
	tofu := e2e.NewBinary(t, tofuBin, fixturePath)

	remoteModuleSource := fakeRemoteModuleSourceEmpty(t)

	tmpDir := t.TempDir()
	sourceAddrFile := filepath.Join(tmpDir, "source-address.txt")
	err := os.WriteFile(sourceAddrFile, []byte(remoteModuleSource), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := tofu.Run("init", "-json", "-var=child_module_source_filename="+sourceAddrFile)
	t.Logf("init completed\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	if err != nil {
		t.Fatalf("unexpected failure: %s", err)
	}
}

func TestEarlyFileInLocalChild(t *testing.T) {
	t.Parallel()

	fixturePath := filepath.Join("testdata", "early-file-in-local-child")
	tofu := e2e.NewBinary(t, tofuBin, fixturePath)

	remoteModuleSource := fakeRemoteModuleSourceEmpty(t)

	tmpDir := t.TempDir()
	sourceAddrFile := filepath.Join(tmpDir, "source-address.txt")
	err := os.WriteFile(sourceAddrFile, []byte(remoteModuleSource), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := tofu.Run("init", "-json", "-var=child_module_source_filename="+sourceAddrFile)
	t.Logf("init completed\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	if err != nil {
		t.Fatalf("unexpected failure: %s", err)
	}
}

func TestEarlyFileInRemoteChildOutside(t *testing.T) {
	t.Parallel()

	fixturePath := filepath.Join("testdata", "early-file-indirect")
	tofu := e2e.NewBinary(t, tofuBin, fixturePath)

	tmpDir := t.TempDir()
	sourceAddrFile := filepath.Join(tmpDir, "source-address.txt")

	remoteModuleSource := fakeRemoteModuleSourceEmpty(t)
	err := os.WriteFile(sourceAddrFile, []byte(remoteModuleSource), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}

	testModuleSource := fakeRemoteModuleSource(t, fmt.Sprintf(`
		module "test" {
			source = file(%q)
		}
	`, sourceAddrFile))

	stdout, stderr, err := tofu.Run("init", "-json", "-var=child_module_source="+testModuleSource)
	t.Logf("init completed\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	if err == nil {
		t.Fatal("unexpected success")
	}

	wantDetail := "filesystem functions used in this context may only access paths under the prefix"
	for diag := range diagnosticsFromJSONOutput(t, stdout) {
		if diag.Severity != "error" {
			continue
		}
		if diag.Summary == "Invalid function argument" && strings.Contains(diag.Detail, wantDetail) {
			// Found the diagnostic we're looking for, so success!
			return
		}
	}
	t.Errorf("no diagnostic representing %q", wantDetail)
}

func TestEarlyFileInIndirectRemoteChildOutside(t *testing.T) {
	t.Parallel()

	// This test is for the fiddly situation where a module in a remote package
	// was called using a local path from another module in that same package,
	// and thus a naive implementation might incorrectly treat it as a
	// locally-sourced module. The decision about whether a module is locally-
	// or remotely-sourced must be based on what package it belongs to, rather
	// than on what shape of source address was used to refer to it.

	fixturePath := filepath.Join("testdata", "early-file-indirect")
	tofu := e2e.NewBinary(t, tofuBin, fixturePath)

	tmpDir := t.TempDir()
	sourceAddrFile := filepath.Join(tmpDir, "source-address.txt")
	remoteModuleSource := fakeRemoteModuleSourceEmpty(t)
	err := os.WriteFile(sourceAddrFile, []byte(remoteModuleSource), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}

	remotePackageDir := t.TempDir()
	err = os.WriteFile(filepath.Join(remotePackageDir, "test.tf"), []byte(`
		module "local_ref" {
			source = "./child"
		}
	`), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}
	err = os.Mkdir(filepath.Join(remotePackageDir, "child"), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}
	err = os.WriteFile(filepath.Join(remotePackageDir, "test.tf"), []byte(fmt.Sprintf(`
		module "file_based_ref" {
			source = file(%q)
		}
	`, sourceAddrFile)), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}

	testModuleSource := remoteModuleSourceForFilepath(t, remotePackageDir)
	stdout, stderr, err := tofu.Run("init", "-json", "-var=child_module_source="+testModuleSource)
	t.Logf("init completed\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	if err == nil {
		t.Fatal("unexpected success")
	}

	wantDetail := "filesystem functions used in this context may only access paths under the prefix"
	for diag := range diagnosticsFromJSONOutput(t, stdout) {
		if diag.Severity != "error" {
			continue
		}
		if diag.Summary == "Invalid function argument" && strings.Contains(diag.Detail, wantDetail) {
			// Found the diagnostic we're looking for, so success!
			return
		}
	}
	t.Errorf("no diagnostic representing %q", wantDetail)
}

func TestEarlyFileInIndirectRemoteChildInside(t *testing.T) {
	t.Parallel()

	fixturePath := filepath.Join("testdata", "early-file-indirect")
	tofu := e2e.NewBinary(t, tofuBin, fixturePath)

	remotePackageDir := t.TempDir()
	err := os.WriteFile(filepath.Join(remotePackageDir, "test.tf"), []byte(`
		module "local_ref" {
			source = "./child"
		}
	`), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}
	err = os.Mkdir(filepath.Join(remotePackageDir, "child"), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}
	// The source address file is inside the module package this time, so this should be allowed
	sourceAddrFile := filepath.Join(remotePackageDir, "source-address.txt")
	remoteModuleSource := fakeRemoteModuleSourceEmpty(t)
	err = os.WriteFile(sourceAddrFile, []byte(remoteModuleSource), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}
	err = os.WriteFile(filepath.Join(remotePackageDir, "child", "child.tf"), []byte(`
		module "file_based_ref" {
			source = file("${path.module}/../source-address.txt")
		}
	`), os.ModePerm)
	if err != nil {
		t.Fatal(err)
	}

	testModuleSource := remoteModuleSourceForFilepath(t, remotePackageDir)
	stdout, stderr, err := tofu.Run("init", "-json", "-var=child_module_source="+testModuleSource)
	t.Logf("init completed\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	if err != nil {
		t.Fatal("unexpected failure")
	}
}
