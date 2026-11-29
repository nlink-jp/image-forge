package cli

import (
	"reflect"
	"testing"

	"github.com/nlink-jp/image-forge/internal/engine"
)

type reported struct {
	f   float64
	msg string
}

// The engine's events reach a job's report: a load as such, progress as
// worded, and a written image as 1 — a finished job does not sit at the
// fraction where decoding began.
func TestRelayProgressReportsLoadStepsAndDone(t *testing.T) {
	events := make(chan engine.Event, 8)
	done := make(chan struct{})
	var got []reported
	go relayProgress(events, func(f float64, m string) { got = append(got, reported{f, m}) }, done)
	events <- engine.Event{Kind: "load", Message: "/models/x.safetensors"}
	events <- engine.Event{Kind: "progress", Progress: 0.5, Message: "step 4/8"}
	events <- engine.Event{Kind: "done", Progress: 1, Output: "/w/a.png", Seed: 7}
	events <- engine.Event{Kind: "error", Message: "ignored"}
	close(events)
	<-done
	want := []reported{{0, "loading model"}, {0.5, "step 4/8"}, {1, "done"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reported %+v, want %+v", got, want)
	}
}

// With no report the events are still drained, so the engine never blocks.
func TestRelayProgressDrainsWithoutAReport(t *testing.T) {
	events := make(chan engine.Event)
	done := make(chan struct{})
	go relayProgress(events, nil, done)
	events <- engine.Event{Kind: "progress", Progress: 0.1}
	close(events)
	<-done
}
