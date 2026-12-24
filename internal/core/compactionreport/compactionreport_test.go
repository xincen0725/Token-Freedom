// Package compactionreport — the legacy compaction_report tests ported, plus
// the in-flight report into X-Apihub-Compacted through the real direct chat
// route.
package compactionreport_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/compactionreport"
)

func TestNoHeaderWhenNothingWasRewritten(t *testing.T) {
	compactionreport.Reset()
	if got := compactionreport.HeaderValue(); got != "" {
		t.Fatalf("header = %q, want empty", got)
	}
}

func TestTheHeaderReportsTheTierAndTheSaving(t *testing.T) {
	compactionreport.Reset()
	compactionreport.Note("summary", 233, 1, 200_351, 6_316)
	value := compactionreport.HeaderValue()
	if value != "summary 233->1 msgs 200351->6316 tok" {
		t.Fatalf("header = %q", value)
	}
}

func TestAReportThatDidNotShrinkSaysNothing(t *testing.T) {
	compactionreport.Reset()
	compactionreport.Note("summary", 10, 10, 100, 100)
	if got := compactionreport.HeaderValue(); got != "" {
		t.Fatalf("header = %q, want empty", got)
	}
}

func TestTheLaterTierWins(t *testing.T) {
	compactionreport.Reset()
	compactionreport.Note("archive", 40, 38, 0, 0)
	compactionreport.Note("summary", 38, 4, 0, 0)
	value := compactionreport.HeaderValue()
	if len(value) < 12 || value[:12] != "summary 38->" {
		t.Fatalf("header = %q", value)
	}
}

func TestResetClearsThePreviousRequest(t *testing.T) {
	compactionreport.Note("summary", 20, 2, 0, 0)
	if compactionreport.HeaderValue() == "" {
		t.Fatal("header missing before reset")
	}
	compactionreport.Reset()
	if got := compactionreport.HeaderValue(); got != "" {
		t.Fatalf("header after reset = %q", got)
	}
}

func TestAnUnknownTierIsIgnored(t *testing.T) {
	compactionreport.Reset()
	compactionreport.Note("", 5, 1, 0, 0)
	if got := compactionreport.HeaderValue(); got != "" {
		t.Fatalf("header = %q, want empty", got)
	}
}

// A report that fired but kept every message reports changed=false; a report
// with a tier and a smaller message count is the only one that says anything.
func TestChangedRequiresTierAndASmallerMessageCount(t *testing.T) {
	if (compactionreport.Report{Tier: "summary", MessagesBefore: 5, MessagesAfter: 5}).Changed() {
		t.Fatal("same count must not count as changed")
	}
	if (compactionreport.Report{Tier: "", MessagesBefore: 5, MessagesAfter: 1}).Changed() {
		t.Fatal("empty tier must not count as changed")
	}
	if !(compactionreport.Report{Tier: "truncate", MessagesBefore: 5, MessagesAfter: 4}).Changed() {
		t.Fatal("smaller count with a tier must count as changed")
	}
	header := compactionreport.Report{Tier: "truncate", MessagesBefore: 5, MessagesAfter: 4, TokensBefore: 90, TokensAfter: 40}.Header()
	if header != "truncate 5->4 msgs 90->40 tok" {
		t.Fatalf("header = %q", header)
	}
}

// Current returns a copy, so a caller holding it cannot mutate the in-flight
// report.
func TestCurrentReturnsACopy(t *testing.T) {
	compactionreport.Reset()
	compactionreport.Note("summary", 9, 2, 0, 0)
	report := compactionreport.Current()
	if report == nil || report.Tier != "summary" {
		t.Fatalf("report = %+v", report)
	}
	report.Tier = "mutated"
	if again := compactionreport.Current(); again.Tier != "summary" {
		t.Fatalf("report mutated through the copy: %+v", again)
	}
	compactionreport.Reset()
}
