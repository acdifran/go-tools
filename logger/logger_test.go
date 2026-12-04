package logger

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
)

func ctxAttrs(ctx context.Context) map[string]string {
	out := map[string]string{}
	attrs, _ := ctx.Value(slogFields).([]slog.Attr)
	for _, a := range attrs {
		out[a.Key] = a.Value.String()
	}
	return out
}

func TestAppendCtxDoesNotMutateParent(t *testing.T) {
	// Spare capacity in the parent's slice is what let sibling appends collide.
	parent := AppendCtx(context.Background(), slog.String("a", "1"))
	parent = AppendCtx(parent, slog.String("b", "2"))
	parent = AppendCtx(parent, slog.String("org", "parent"))

	// Replacing an existing key.
	orgA := AppendCtx(parent, slog.String("org", "A"))
	orgB := AppendCtx(parent, slog.String("org", "B"))

	// Appending a new key.
	newX := AppendCtx(parent, slog.String("new", "X"))
	newY := AppendCtx(parent, slog.String("new", "Y"))

	cases := []struct {
		name string
		ctx  context.Context
		want map[string]string
	}{
		{"parent", parent, map[string]string{"a": "1", "b": "2", "org": "parent"}},
		{"orgA", orgA, map[string]string{"a": "1", "b": "2", "org": "A"}},
		{"orgB", orgB, map[string]string{"a": "1", "b": "2", "org": "B"}},
		{"newX", newX, map[string]string{"a": "1", "b": "2", "org": "parent", "new": "X"}},
		{"newY", newY, map[string]string{"a": "1", "b": "2", "org": "parent", "new": "Y"}},
	}
	for _, tc := range cases {
		got := ctxAttrs(tc.ctx)
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Run with -race: deriving from a shared parent used to write into the parent's slice.
func TestAppendCtxConcurrent(t *testing.T) {
	parent := AppendCtx(context.Background(), slog.String("a", "1"))
	parent = AppendCtx(parent, slog.String("b", "2"))
	parent = AppendCtx(parent, slog.String("org", "parent"))

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			want := fmt.Sprint(i)
			for range 1000 {
				replaced := AppendCtx(parent, slog.String("org", want))
				appended := AppendCtx(parent, slog.String("new", want))
				if got := ctxAttrs(replaced)["org"]; got != want {
					t.Errorf("replaced org = %q, want %q", got, want)
					return
				}
				if got := ctxAttrs(appended)["new"]; got != want {
					t.Errorf("appended new = %q, want %q", got, want)
					return
				}
			}
		})
	}
	wg.Wait()

	if got := ctxAttrs(parent)["org"]; got != "parent" {
		t.Errorf("parent org = %q, want %q", got, "parent")
	}
}
