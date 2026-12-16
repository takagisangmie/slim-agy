package tests

import (
	"agy/internal/cascade"
	"context"
	"testing"
	"time"
)

func TestNestedBackgroundLifetime(t *testing.T) {
	m := cascade.New(t.TempDir())
	_, release, e := m.AcquireExecution(t.Context(), "parent", "")
	must(t, e)
	release()
	_, release, e = m.AcquireExecution(t.Context(), "child", "parent")
	must(t, e)
	finish := m.Track("child", false)
	release()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check(t, m.WaitForConversationFullyIdle(ctx, "parent") != nil, "parent ignored descendant")
	_, _, e = m.AcquireExecution(t.Context(), "parent", "child")
	check(t, e != nil, "cycle allowed")
	finish()
	short, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	must(t, m.WaitForConversationFullyIdle(short, "parent"))
}
