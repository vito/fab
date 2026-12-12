package main

import (
	"bytes"
	"os"
	"os/exec"
	"testing"
)

// runMainEnv makes the test binary run main() with the arguments after
// "--" instead of the tests, so a test can check main's output and exit
// status in a subprocess.
const runMainEnv = "FAB_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) == "1" {
		for i, arg := range os.Args {
			if arg == "--" {
				os.Args = append([]string{"fab"}, os.Args[i+1:]...)
				break
			}
		}
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestVersion(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$", "--", "version")
	cmd.Env = append(os.Environ(), runMainEnv+"=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("fab version: %v\nstderr: %s", err, stderr.String())
	}
	if got, want := stdout.String(), "fab dev\n"; got != want {
		t.Errorf("fab version printed %q, want %q", got, want)
	}
	if stderr.Len() != 0 {
		t.Errorf("fab version wrote to stderr: %q", stderr.String())
	}
}
