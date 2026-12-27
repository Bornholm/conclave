// Package testutil provides helpers shared by the test suites.
package testutil

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

var (
	buildOnce sync.Once
	buildDir  string
	buildPath string
	buildErr  error

	// cleansUp says Run is there to remove what TestAgent builds.
	cleansUp bool
)

// Run runs the tests of a package, then removes the fake agent they built, and
// returns the exit code. A package that uses TestAgent calls it from TestMain:
// the binary outlives each test, so no t.Cleanup can remove it.
func Run(m *testing.M) int {
	cleansUp = true
	code := m.Run()
	if buildDir != "" {
		if err := os.RemoveAll(buildDir); err != nil {
			fmt.Fprintf(os.Stderr, "remove the test agent: %v\n", err)
		}
	}
	return code
}

// TestAgent builds the fake agent binary once per test process and returns its
// path. The package's TestMain must go through Run, which removes it.
func TestAgent(t testing.TB) string {
	t.Helper()
	if !cleansUp {
		t.Fatal("testutil.TestAgent needs a TestMain that calls testutil.Run, or its binary stays in the temporary directory")
	}
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "conclave-testagent-")
		if err != nil {
			buildErr = err
			return
		}
		buildDir = dir
		buildPath = filepath.Join(dir, "testagent")
		if runtime.GOOS == "windows" {
			buildPath += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", buildPath, "github.com/bornholm/conclave/internal/testagent")
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = err
			_ = out
			t.Logf("build testagent: %s", out)
		}
	})
	if buildErr != nil {
		t.Fatalf("build testagent: %v", buildErr)
	}
	return buildPath
}
