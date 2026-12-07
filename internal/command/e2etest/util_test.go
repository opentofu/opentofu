// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package e2etest

import (
	"encoding/json"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type jsonOutputDiagnosticMessage struct {
	Module     string               `json:"@module"` // should be "tofu.ui"
	Type       string               `json:"type"`    // should be "diagnostic"
	Diagnostic jsonOutputDiagnostic `json:"diagnostic"`
}

type jsonOutputDiagnostic struct {
	Severity string `json:"severity"`
	Summary  string `json:"summary"`
	Detail   string `json:"detail"`
}

// diagnosticsFromJSONOuput takes the stdout string from a command run with
// OpenTofu's JSON UI output mode enabled and returns a sequence over any
// diagnostics that appear in the output, to help in writing tests that expect
// specific diagnostics to have occurred without them being brittle by parsing
// human-oriented output.
//
// Use this only for tests where the internal functionality is the important
// thing and the UI is less important, since a test using this is less likely
// to fail if we accidentally change something about the human-oriented output.
//
// If JSON parsing fails at any point, this function automatically halts the
// calling test by calling FailNow on the given [testing.TB], after also
// logging something about the error.
func diagnosticsFromJSONOutput(t testing.TB, stdout string) iter.Seq[jsonOutputDiagnostic] {
	t.Helper()

	r := strings.NewReader(stdout)
	dec := json.NewDecoder(r)
	return func(yield func(jsonOutputDiagnostic) bool) {
		t.Helper()
		for dec.More() {
			var msg jsonOutputDiagnosticMessage
			err := dec.Decode(&msg)
			if err != nil {
				t.Fatalf("invalid JSON output: %s", err)
			}
			if msg.Module != "tofu.ui" {
				// Some non-UI log output, then? Ignored.
				continue
			}
			if msg.Type != "diagnostic" {
				// A non-diagnostic message, so ignored.
				continue
			}
			if !yield(msg.Diagnostic) {
				break
			}
		}
	}
}

// fakeRemoteModuleSourceEmpty creates a temporary directory containing an empty
// OpenTofu module and returns a "file:" URI referring to it, thereby forcing
// the module installer to treat it as coming from a remote module package
// even though we're not accessing anything outside of this computer.
func fakeRemoteModuleSourceEmpty(t *testing.T) string {
	t.Helper()

	return fakeRemoteModuleSource(t, "")
}

func fakeRemoteModuleSource(t *testing.T, src string) string {
	t.Helper()

	moduleDir := t.TempDir()
	err := os.WriteFile(filepath.Join(moduleDir, "test.tf"), []byte(src), os.ModePerm)
	if err != nil {
		t.Fatalf("failed to create file for module in %s: %s", moduleDir, err)
	}
	return remoteModuleSourceForFilepath(t, moduleDir)
}

// remoteModuleSourceForFilepath returns a form of the given filepath that
// OpenTofu should interpret as being a "remote" source address even though it
// refers to the local filesystem, by relying on the documented guarantee that
// absolute paths are treated as if they are remote.
func remoteModuleSourceForFilepath(t *testing.T, p string) string {
	t.Helper()

	// This is not a completely robust implementation of file: URL construction,
	// but it's enough to cause go-getter to treat a local path as if it's
	// a remote source.
	absPath, err := filepath.Abs(p)
	if err != nil {
		t.Fatalf("can't make %s absolute: %s", p, err)
	}

	return absPath
}
