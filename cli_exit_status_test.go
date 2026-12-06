package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestCLIInvalidHashesExitStatus(t *testing.T) {
	const child = "MANTICORE_CLI_TEST_EXIT_STATUS"
	if os.Getenv(child) != "" {
		os.Args = []string{os.Args[0], "--target", "127.0.0.1", "--hashes", "invalid"}
		main()
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCLIInvalidHashesExitStatus$")
	cmd.Env = append(os.Environ(), child+"=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !strings.Contains(string(out), "Error creating credentials") || !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("CLI output = %s; error = %v; want credential diagnostic and exit code 1", out, err)
	}
}
