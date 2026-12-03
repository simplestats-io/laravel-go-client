package simplestats

import "context"

// The queued jobs are internal, these aliases let the tests inspect them.
type (
	SendAPIRequest = sendAPIRequest
	SendPageViews  = sendPageViews
	View           = view
)

const FlushTick = flushTick

var PhpURLEncode = phpURLEncode

func (j sendPageViews) Payload() map[string]any { return j.payload() }

// Buffered counts the views the buffer of ctx's application holds.
func Buffered(ctx context.Context) int {
	b := From(ctx).pageViews
	b.mu.Lock()
	defer b.mu.Unlock()

	return len(b.entries)
}

var SkipCandidates = skipCandidates
