package cli

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/buildinfo"

	"github.com/spf13/cobra"
)

// TestVersionCmdPrintsVersionVariable verifies that `sshmgr version`
// prints the buildinfo.Version package variable — so an ldflags -X override at
// release time is exactly what the user sees. Uses the same SetOut capture
// pattern as cli_smoke_test.go (which is why versionCmd must write to
// cmd.OutOrStdout(), not fmt.Println).
func TestVersionCmdPrintsVersionVariable(t *testing.T) {
	saved := buildinfo.Version
	buildinfo.Version = "9.9.9-test"
	t.Cleanup(func() { buildinfo.Version = saved })

	root := NewRootCmd()
	root.SetArgs([]string{"version"})
	out := &bytes.Buffer{}
	root.SetOut(out)

	if err := root.Execute(); err != nil {
		t.Fatalf("execute version: %v", err)
	}

	if got := strings.TrimSpace(out.String()); got != "9.9.9-test" {
		t.Fatalf("version output = %q, want %q", got, "9.9.9-test")
	}
}

// TestRootHelpStartsWithFirstRunGuide pins the two newcomer lines at the very
// top of the root help: a first-time user must see `sshmgr ui` before the
// command list.
func TestRootHelpStartsWithFirstRunGuide(t *testing.T) {
	root := NewRootCmd()
	out := &bytes.Buffer{}
	root.SetOut(out)
	root.SetArgs([]string{})
	if err := root.Execute(); err != nil {
		t.Fatalf("execute root without args: %v", err)
	}
	got := out.String()
	for _, want := range []string{
		"第一次使用 sshmgr？请运行 `sshmgr ui`",
		"已经初始化过？运行 `sshmgr ui`",
		"Available Commands:",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("root help missing %q:\n%s", want, got)
		}
	}
	if !strings.HasPrefix(got, "第一次使用 sshmgr") {
		t.Fatalf("the first-run guide must be the first help lines:\n%s", got)
	}
}

// TestRootRuntimeErrorPrintsNoUsage: an error produced inside RunE must print
// the error once without the Usage block.
func TestRootRuntimeErrorPrintsNoUsage(t *testing.T) {
	root := NewRootCmd()
	out := &bytes.Buffer{}
	errOut := &bytes.Buffer{}
	root.SetOut(out)
	root.SetErr(errOut)
	root.SetArgs([]string{"servers", "ls"})
	err := root.Execute()
	if err == nil {
		t.Fatal("servers ls on an unresolved vault must fail")
	}
	if strings.Contains(errOut.String(), "Usage:") {
		t.Fatalf("runtime error must not print Usage:\n%s", errOut.String())
	}
	if strings.Count(errOut.String(), err.Error()) != 1 {
		t.Fatalf("runtime error must be printed exactly once (got %d):\n%s",
			strings.Count(errOut.String(), err.Error()), errOut.String())
	}
}

// TestRootFlagErrorStillPrintsUsage: a flag mistake happens before RunE, so
// Usage stays visible for the user.
func TestRootFlagErrorStillPrintsUsage(t *testing.T) {
	root := NewRootCmd()
	out := &bytes.Buffer{}
	errOut := &bytes.Buffer{}
	root.SetOut(out)
	root.SetErr(errOut)
	root.SetArgs([]string{"servers", "ls", "--no-such-flag"})
	err := root.Execute()
	if err == nil {
		t.Fatal("unknown flag must fail")
	}
	if !strings.Contains(out.String()+errOut.String(), "Usage:") {
		t.Fatalf("flag error must keep Usage:\n%s\n%s", out.String(), errOut.String())
	}
}

// TestRootArgumentErrorStillPrintsUsage: argument-count mistakes are usage
// mistakes too.
func TestRootArgumentErrorStillPrintsUsage(t *testing.T) {
	root := NewRootCmd()
	out := &bytes.Buffer{}
	errOut := &bytes.Buffer{}
	root.SetOut(out)
	root.SetErr(errOut)
	root.SetArgs([]string{"init", "unexpected-argument"})
	if err := root.Execute(); err == nil {
		t.Fatal("unexpected argument must fail")
	}
	if !strings.Contains(out.String()+errOut.String(), "Usage:") {
		t.Fatalf("argument error must keep Usage:\n%s\n%s", out.String(), errOut.String())
	}
}

// TestRootEntrypointActionFor is the pure decision: only a double-clicked
// invocation with no arguments starts the management interface.
func TestRootEntrypointActionFor(t *testing.T) {
	if got := rootEntrypointActionFor(0, true); got != rootEntrypointUI {
		t.Fatalf("double click without arguments must start the UI, got %v", got)
	}
	for _, tc := range []struct {
		args     int
		explorer bool
	}{
		{0, false},
		{1, true},
		{1, false},
	} {
		if got := rootEntrypointActionFor(tc.args, tc.explorer); got != rootEntrypointHelp {
			t.Fatalf("args=%d explorer=%v must show help, got %v", tc.args, tc.explorer, got)
		}
	}
}

// TestCobraWindowsMouseTrapDisabled: cobra's built-in mousetrap hook prints an
// English splash and exits before any RunE. The project's own double-click
// entrypoint must be the only Windows Explorer behavior.
func TestCobraWindowsMouseTrapDisabled(t *testing.T) {
	_ = NewRootCmd()
	if cobra.MousetrapHelpText != "" {
		t.Fatalf("cobra's built-in mousetrap must stay disabled, got %q", cobra.MousetrapHelpText)
	}
}

// TestRootFromExplorerRunsUIAndWaitsOnError drives the double-click path with
// injected seams: the window message is printed, the UI runner is used, and a
// failure waits for Enter.
func TestRootFromExplorerRunsUIAndWaitsOnError(t *testing.T) {
	previousExplorer, previousRun, previousWait := entryStartedByExplorer, entryRunUI, entryWaitForEnter
	entryStartedByExplorer = func() bool { return true }
	entryRunUI = func(*cobra.Command) error { return nil }
	waited := false
	entryWaitForEnter = func(io.Reader) { waited = true }
	t.Cleanup(func() {
		entryStartedByExplorer, entryRunUI, entryWaitForEnter = previousExplorer, previousRun, previousWait
	})

	root := NewRootCmd()
	out := &bytes.Buffer{}
	root.SetOut(out)
	root.SetArgs([]string{})
	if err := root.Execute(); err != nil {
		t.Fatalf("successful UI start must not fail: %v", err)
	}
	if !strings.Contains(out.String(), "请保持这个窗口打开，关闭窗口就会停止管理界面。") {
		t.Fatalf("double-click start must explain the window stays open:\n%s", out.String())
	}
	if waited {
		t.Fatal("a successful start must not wait for Enter")
	}

	entryRunUI = func(*cobra.Command) error { return errors.New("boom") }
	root = NewRootCmd()
	out = &bytes.Buffer{}
	errOut := &bytes.Buffer{}
	root.SetOut(out)
	root.SetErr(errOut)
	root.SetArgs([]string{})
	if err := root.Execute(); err == nil || err.Error() != "boom" {
		t.Fatalf("UI failure must be returned, got %v", err)
	}
	if !waited {
		t.Fatal("a failed double-click start must wait for Enter")
	}
}
