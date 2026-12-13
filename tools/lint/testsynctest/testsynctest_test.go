package testsynctest_test

import (
	"testing"

	"github.com/chorong-sh/chorong/tools/lint/internal/testtimeutil"
	"github.com/chorong-sh/chorong/tools/lint/testsynctest"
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

// Non-test files must be ignored even when calling time.Sleep or <-time.After.
func ProductionSleep() {
	time.Sleep(time.Millisecond)
	<-time.After(time.Millisecond)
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

func TestSleepOutsideBubble(t *testing.T) {
	time.Sleep(time.Millisecond) // want "avoid wall-clock time.Sleep in tests"
	talias.Sleep(time.Millisecond) // want "avoid wall-clock time.Sleep in tests"
	go func() {
		time.Sleep(time.Millisecond) // want "avoid wall-clock time.Sleep in tests"
	}()
}

func TestSleepInsideBubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Millisecond)
		go func() {
			time.Sleep(time.Millisecond)
		}()
		<-time.After(time.Millisecond)
	})
}

func TestNestedSubtestBubble(t *testing.T) {
	t.Run("sub", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(time.Millisecond)
		})
	})
}

func TestFakeSynctestNotExempt(t *testing.T) {
	fakesync.Test(t, func(t *testing.T) {
		time.Sleep(time.Millisecond) // want "avoid wall-clock time.Sleep in tests"
	})
}

func TestSuppressed(t *testing.T) {
	time.Sleep(time.Millisecond) //nolint:testsynctest // OS integration test: real PTY
	time.Sleep(time.Millisecond) //nolint:all
	time.Sleep(time.Millisecond) //nolint
	time.Sleep(time.Millisecond) //nolint:otherlinter // want "avoid wall-clock time.Sleep in tests"
}

//nolint:testsynctest // function-level exemption for exec.Command process test
func TestFunctionLevelSuppression(t *testing.T) {
	time.Sleep(time.Millisecond)
}

func TestTimeAfterPatterns(t *testing.T) {
	<-time.After(time.Millisecond) // want "avoid idle <-time.After in tests"

	select {
	case <-time.After(time.Millisecond): // want "avoid idle <-time.After in tests"
	}

	ch := make(chan struct{})
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("timeout")
	}

	_ = time.After(time.Millisecond)
}
`,
		"sample/external_test.go": `package sample_test

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestExternal(t *testing.T) {
	time.Sleep(time.Millisecond) // want "avoid wall-clock time.Sleep in tests"
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Millisecond)
	})
}
`,
	}

	testtimeutil.RunModuleTests(t, testsynctest.Analyzer, files, "./sample")
}
