// Exports the wasi:cli/run@0.3.0 entry point used when this binary is
// built as a WASI Preview 3 component via componentize-go, which sets
// the componentizego_async build tag itself for any world using async
// features. A plain `GOOS=wasip1 go build` core-module build does not
// set this tag, so this file — and its dependency on
// go.bytecodealliance.org/pkg/wit/runtime, which requires the
// -buildmode=c-shared component build — is correctly excluded from it.

//go:build componentizego_async

package main

import (
	witAsync "go.bytecodealliance.org/pkg/wit/async"
	witRuntime "go.bytecodealliance.org/pkg/wit/runtime"
	"runtime"

	"github.com/opentofu/opentofu/cmd/tofu/wasi_cli_exit"
)

var staticPinner = runtime.Pinner{}
var exportReturnArea = uintptr(witRuntime.Allocate(&staticPinner, 0, 1))
var syncExportPinner = runtime.Pinner{}

//go:wasmexport [async-lift]wasi:cli/run@0.3.0#run
func wasm_export_wasi_cli_run_run() int32 {
	return int32(witAsync.Run(func() {

		code := realMain()
		// realMain's real callers always terminate the process via
		// os.Exit(code) immediately, regardless of value, because some
		// goroutines it starts (e.g. the shutdown-signal listener) block
		// forever otherwise. ExitWithCode traps the component and never
		// returns, mirroring that.
		wasi_cli_exit.ExitWithCode(uint8(code))

	}))
}

//go:wasmexport [callback][async-lift]wasi:cli/run@0.3.0#run
func wasm_export_callback_wasi_cli_run_run(event0 uint32, event1 uint32, event2 uint32) uint32 {
	return witAsync.Callback(event0, event1, event2)
}
