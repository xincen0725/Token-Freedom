package render_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/render"
)

// The live Responses writer and the buffered RenderResponsesStream must
// produce the same frames for the same events (single grammar source).
func TestResponsesStreamWriterMatchesBufferedRenderer(t *testing.T) {
	events := []contracts.CanonicalEvent{
		text("he"),
		text("llo"),
		usageEvent(),
		done("stop"),
	}
	buffered := render.RenderResponsesStream(events, "mock-model")
	writer := render.NewResponsesStreamWriter("mock-model")
	for _, event := range events {
		writer.Feed(event, "mock-model")
	}
	writer.Close("mock-model")
	live := writer.Frames()
	if len(live) != len(buffered) {
		t.Fatalf("frame count live=%d buffered=%d", len(live), len(buffered))
	}
	for i := range live {
		if normalizeFrame(live[i]) != normalizeFrame(buffered[i]) {
			t.Errorf("frame %d differs:\n live: %s\n buff: %s", i, normalizeFrame(live[i]), normalizeFrame(buffered[i]))
		}
	}
}

func TestResponsesStreamWriterLiveEventOrderAndClosers(t *testing.T) {
	writer := render.NewResponsesStreamWriter("m")
	if got := writer.Frames(); len(got) != 1 || !strings.HasPrefix(got[0], "event: response.created\n") {
		t.Fatalf("created must be seeded: %v", got)
	}
	first := writer.Feed(text("a"), "m")
	names := []string{}
	for _, frame := range first {
		names = append(names, strings.SplitN(strings.TrimPrefix(frame, "event: "), "\n", 2)[0])
	}
	want := "response.output_item.added,response.content_part.added,response.output_text.delta"
	if strings.Join(names, ",") != want {
		t.Fatalf("first feed events = %v, want %s", names, want)
	}
	second := writer.Feed(text("b"), "m")
	if len(second) != 1 || !strings.HasPrefix(second[0], "event: response.output_text.delta\n") {
		t.Fatalf("second feed: %v", second)
	}
	// reasoning deltas and done carry no Responses frames of their own.
	if got := writer.Feed(contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: strPtr("think")}, "m"); len(got) != 0 {
		t.Fatalf("reasoning frame: %v", got)
	}
	if got := writer.Feed(done("stop"), "m"); len(got) != 0 {
		t.Fatalf("done frame: %v", got)
	}
	closing := writer.Close("m")
	closeNames := []string{}
	for _, frame := range closing {
		closeNames = append(closeNames, strings.SplitN(strings.TrimPrefix(frame, "event: "), "\n", 2)[0])
	}
	wantClose := "response.output_text.done,response.content_part.done,response.output_item.done,response.completed"
	if strings.Join(closeNames, ",") != wantClose {
		t.Fatalf("close events = %v, want %s", closeNames, wantClose)
	}
	if again := writer.Close("m"); again != nil {
		t.Fatalf("Close must be idempotent: %v", again)
	}
	if !writer.Closed() {
		t.Fatal("Closed after Close")
	}
}

func TestResponsesStreamWriterErrorEmitsFailedAndStops(t *testing.T) {
	writer := render.NewResponsesStreamWriter("m")
	writer.Feed(text("partial"), "m")
	frames := writer.Feed(errorEvent("upstream_error", "boom"), "m")
	if len(frames) != 1 || !strings.HasPrefix(frames[0], "event: response.failed\n") {
		t.Fatalf("error frames: %v", frames)
	}
	if !strings.Contains(frames[0], `"status":"failed"`) || !strings.Contains(frames[0], `"code":"upstream_error"`) || !strings.Contains(frames[0], `"message":"boom"`) {
		t.Fatalf("failed payload: %s", frames[0])
	}
	if !writer.Closed() || writer.Close("m") != nil {
		t.Fatal("error frame must end the stream; no closing frames follow")
	}
	if got := writer.Feed(text("later"), "m"); got != nil {
		t.Fatalf("frames after failure: %v", got)
	}
	all := strings.Join(writer.Frames(), "")
	if strings.Contains(all, "response.completed") {
		t.Fatalf("no response.completed after failure: %s", all)
	}
}

func TestResponsesStreamWriterEmptyTurnStillCompletes(t *testing.T) {
	writer := render.NewResponsesStreamWriter("m")
	closing := writer.Close("m")
	joined := strings.Join(closing, "")
	if !strings.Contains(joined, "response.completed") || !strings.Contains(joined, `"type":"message"`) {
		t.Fatalf("empty turn close: %s", joined)
	}
	if !strings.Contains(joined, `"source":"estimated"`) {
		t.Fatalf("empty turn usage must be estimated: %s", joined)
	}
}

func strPtr(s string) *string { return &s }
