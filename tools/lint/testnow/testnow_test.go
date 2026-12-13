package testnow_test

import (
	"testing"

	"github.com/chorong-sh/chorong/tools/lint/internal/testtimeutil"
	"github.com/chorong-sh/chorong/tools/lint/testnow"
)

func TestAnalyzer(t *testing.T) {
	files := map[string]string{
		"fakesync/fakesync.go": `package fakesync

import "testing"

func Test(t *testing.T, fn func(*testing.T)) {
	fn(t)
}
`,
		"sample/sample.go": `package sample

import "time"

// Non-test files must be ignored.
func ProductionNow() time.Time {
	return time.Now()
}
`,
		"sample/sample_test.go": `package sample

import (
	"testing"
	"testing/synctest"
	"time"
	talias "time"

	"example.com/test/fakesync"
)

func useClock(fn func() time.Time) { _ = fn }

func TestNowOutsideBubble(t *testing.T) {
	_ = time.Now()   // want "avoid unpinned time.Now\\(\\) in tests"
	_ = talias.Now() // want "avoid unpinned time.Now\\(\\) in tests"
	useClock(time.Now)
}

func TestNowInsideBubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_ = time.Now()
		go func() {
			_ = time.Now()
		}()
	})
}

func TestFakeSynctestNotExempt(t *testing.T) {
	fakesync.Test(t, func(t *testing.T) {
		_ = time.Now() // want "avoid unpinned time.Now\\(\\) in tests"
	})
}

func TestSuppressed(t *testing.T) {
	_ = time.Now() //nolint:testnow // wall-clock required for OS file mtime check
	_ = time.Now() //nolint:all
	_ = time.Now() //nolint
	if !time.Now().IsZero() { //nolint:testnow // inline header suppression
	}
	_ = time.Now() //nolint:otherlinter // want "avoid unpinned time.Now\\(\\) in tests"
}

//nolint:testnow // function-level exemption
func TestFunctionLevelSuppression(t *testing.T) {
	_ = time.Now()
}
`,
		"sample/external_test.go": `package sample_test

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestExternal(t *testing.T) {
	_ = time.Now() // want "avoid unpinned time.Now\\(\\) in tests"
	synctest.Test(t, func(t *testing.T) {
		_ = time.Now()
	})
}
`,
	}

	testtimeutil.RunModuleTests(t, testnow.Analyzer, files, "./sample")
}
