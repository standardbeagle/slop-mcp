package server

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/standardbeagle/slop-mcp/internal/registry"
)

// TestHandleRunSlop_ConcurrentPipeline exercises many concurrent run_slop calls
// that each use pipeline builtins (map/reduce): their callbacks must stay with
// their own runtime. Run with -race to catch regressions.
func TestHandleRunSlop_ConcurrentPipeline(t *testing.T) {
	s := mockServer([]registry.ToolInfo{})
	ctx := context.Background()

	const workers = 24
	var wg sync.WaitGroup
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			// sum of (x*2) for x in [1..n+3] via map + reduce; result is
			// deterministic per-worker so cross-runtime misrouting would corrupt it.
			hi := n + 3
			script := fmt.Sprintf(`reduce(map([%s], (x) -> x * 2), (a, b) -> a + b, 0)`, rangeList(1, hi))
			_, output, err := s.handleRunSlop(ctx, &mcp.CallToolRequest{}, RunSlopInput{Script: script})
			if err != nil {
				errs <- fmt.Errorf("worker %d: %w", n, err)
				return
			}
			want := int64(0)
			for x := 1; x <= hi; x++ {
				want += int64(x) * 2
			}
			got, ok := output.Result.(int64)
			if !ok || got != want {
				errs <- fmt.Errorf("worker %d: got %v (%T), want %d", n, output.Result, output.Result, want)
			}
		}(i)
	}

	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// TestHandleRunSlop_ConcurrentRandom runs scripts that seed and use the random_*
// and gen_* builtins side by side. Each runtime has its own generator, so a
// script must get what its seed gives when it runs alone. Run with -race.
func TestHandleRunSlop_ConcurrentRandom(t *testing.T) {
	s := mockServer([]registry.ToolInfo{})
	run := func(seed int) (string, error) {
		script := fmt.Sprintf(`random_seed(%d)
out = []
for i in range(50):
    out = out + [[random_int(1, 1000000), random_float(0, 1), random_choice([1, 2, 3, 4]), random_shuffle([1, 2, 3, 4]), random_hex(8), gen_name(), gen_email(), gen_words(3), gen_color()]]
out`, seed)
		_, output, err := s.handleRunSlop(context.Background(), &mcp.CallToolRequest{}, RunSlopInput{Script: script})
		return fmt.Sprint(output.Result), err
	}

	const workers = 24
	want := make([]string, workers)
	seen := make(map[string]bool, workers)
	for i := range want {
		var err error
		if want[i], err = run(i); err != nil {
			t.Fatalf("seed %d alone: %v", i, err)
		}
		seen[want[i]] = true
	}
	if len(seen) != workers {
		t.Fatalf("%d seeds gave %d different results", workers, len(seen))
	}

	var wg sync.WaitGroup
	for i := range want {
		wg.Go(func() {
			got, err := run(i)
			if err != nil {
				t.Errorf("seed %d: %v", i, err)
			} else if got != want[i] {
				t.Errorf("seed %d: got another result than when run alone", i)
			}
		})
	}
	wg.Wait()
}

func rangeList(lo, hi int) string {
	out := ""
	for i := lo; i <= hi; i++ {
		if i > lo {
			out += ", "
		}
		out += fmt.Sprintf("%d", i)
	}
	return out
}
