package job

import (
	"errors"
	"fmt"
	"testing"
)

// diagram is the stateDiagram of design section 7, one line per arrow, with
// the "pp" composite written out as its three substates.
var diagram = []struct {
	from []State
	to   State
}{
	{one(Queued), Failed},
	{one(Queued), Downloading},
	{one(Downloading), Queued},
	{one(Downloading), Failed},
	{one(Downloading), Downloaded},
	{one(Downloaded), Verifying},
	{one(Verifying), Repairing},
	{one(Verifying), Extracting},
	{one(Repairing), Extracting},
	{pp, Downloaded},
	{pp, Failed},
	{pp, Moving},
	{one(Moving), Completed},
	{one(Moving), Failed},
	{one(Queued), Deleted},
	{one(Downloading), Deleted},
	{one(Downloaded), Deleted},
	{pp, Deleted},
	{one(Moving), Deleted},
	{one(Completed), Deleted},
	{one(Failed), Deleted},
}

var pp = []State{Verifying, Repairing, Extracting}

func one(s State) []State { return []State{s} }

func TestValidateMove(t *testing.T) {
	legal := map[[2]State]bool{}
	for _, e := range diagram {
		for _, f := range e.from {
			legal[[2]State{f, e.to}] = true
		}
	}
	all := append([]State{"", "paused"}, States...)
	var nLegal, nIllegal int
	for _, from := range all {
		for _, to := range all {
			want := legal[[2]State{from, to}]
			t.Run(string(from)+"->"+string(to), func(t *testing.T) {
				err := ValidateMove(from, to)
				if want && err != nil {
					t.Fatalf("legal move rejected: %v", err)
				}
				if !want && !errors.Is(err, ErrIllegalMove) {
					t.Fatalf("illegal move: got %v, want ErrIllegalMove", err)
				}
			})
			if want {
				nLegal++
			} else {
				nIllegal++
			}
		}
	}
	if nLegal != 29 {
		t.Fatalf("diagram expands to %d legal moves, want 29", nLegal)
	}
	t.Logf("%d legal, %d illegal moves checked", nLegal, nIllegal)
}

func TestParseState(t *testing.T) {
	for _, s := range States {
		got, err := ParseState(string(s))
		if err != nil || got != s {
			t.Errorf("ParseState(%q) = %q, %v", s, got, err)
		}
	}
	if _, err := ParseState("paused"); !errors.Is(err, ErrUnknownState) {
		t.Errorf("ParseState(paused) err = %v, want ErrUnknownState", err)
	}
}

func TestReasons(t *testing.T) {
	want := []string{"missing_articles", "encrypted", "unsafe_entry", "repair_failed", "tool_failed", "publish_failed"}
	for _, s := range want {
		if _, err := ParseReason(s); err != nil {
			t.Errorf("ParseReason(%q): %v", s, err)
		}
	}
	if len(Reasons) != len(want) {
		t.Errorf("Reasons has %d codes, want %d", len(Reasons), len(want))
	}
	if _, err := ParseReason("disk_full"); !errors.Is(err, ErrUnknownReason) {
		t.Errorf("ParseReason(disk_full) err = %v, want ErrUnknownReason", err)
	}
}

func TestReasonErrorAs(t *testing.T) {
	cause := errors.New("unrar exit 11")
	err := fmt.Errorf("unpack: %w", &ReasonError{Reason: ReasonEncrypted, Err: cause})
	var re *ReasonError
	if !errors.As(err, &re) || re.Reason != ReasonEncrypted {
		t.Fatalf("errors.As: got %v", re)
	}
	if !errors.Is(err, cause) {
		t.Fatal("ReasonError does not unwrap to its cause")
	}
}
