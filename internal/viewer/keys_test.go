package viewer

import (
	"os"
	"testing"
	"time"
)

// feedKey writes raw input bytes to a pipe standing in for the terminal and
// returns the key readSingleChar decodes from them.
func feedKey(t *testing.T, in string) byte {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer r.Close()
	if _, err := w.WriteString(in); err != nil {
		t.Fatalf("write: %v", err)
	}
	w.Close()

	saved := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = saved }()

	d := &DocumentViewer{}
	return d.readSingleChar()
}

func TestPagingStepsBySpread(t *testing.T) {
	cases := []struct {
		name string
		mode string
		keys []byte
		want int // currentPage after the keys, starting from page 0
	}{
		{"single mode pages one at a time", "", []byte{'j', 'j'}, 2},
		{"spread pages two at a time", "horizontal", []byte{'j', 'j'}, 4},
		{"spread also stacked vertically", "vertical", []byte{'j'}, 2},
		{"shift offsets a spread by one", "horizontal", []byte{'j', 'J'}, 3},
		{"shift back one from a spread", "horizontal", []byte{'j', 'j', 'K'}, 3},
		{"spread back steps two", "horizontal", []byte{'j', 'j', 'k'}, 2},
		{"shift is a single page in single mode", "", []byte{'J', 'J'}, 2},
		{"space follows the spread step", "horizontal", []byte{' '}, 2},
		{"arrows page like j/k", "", []byte{keyArrowNext, keyArrowNext, keyArrowPrev}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &DocumentViewer{dualPageMode: tc.mode, textPages: []int{0, 1, 2, 3, 4, 5, 6, 7}}
			for _, k := range tc.keys {
				d.handleInput(k)
			}
			if d.currentPage != tc.want {
				t.Errorf("currentPage = %d, want %d", d.currentPage, tc.want)
			}
		})
	}
}

func TestPagingClampsAtEnds(t *testing.T) {
	// An odd page count leaves a lone last page: a two-page step from page 3
	// must still land on it rather than stall on the last full spread.
	d := &DocumentViewer{dualPageMode: "horizontal", textPages: []int{0, 1, 2, 3, 4}}
	d.currentPage = 3
	d.handleInput('j')
	if d.currentPage != 4 {
		t.Errorf("forward from 3 of 0..4: currentPage = %d, want 4", d.currentPage)
	}
	d.handleInput('j')
	if d.currentPage != 4 {
		t.Errorf("forward past the end: currentPage = %d, want 4", d.currentPage)
	}
	d.currentPage = 1
	d.handleInput('k')
	if d.currentPage != 0 {
		t.Errorf("back from 1: currentPage = %d, want 0", d.currentPage)
	}
	d.handleInput('k')
	if d.currentPage != 0 {
		t.Errorf("back past the start: currentPage = %d, want 0", d.currentPage)
	}
}

func TestHalfPageModeStillHalfSteps(t *testing.T) {
	d := &DocumentViewer{dualPageMode: "half", textPages: []int{0, 1, 2}}
	d.handleInput('j')
	if d.currentPage != 0 || d.halfPageOffset != 1 {
		t.Fatalf("first j: page %d offset %d, want page 0 offset 1", d.currentPage, d.halfPageOffset)
	}
	d.handleInput('j')
	if d.currentPage != 1 || d.halfPageOffset != 0 {
		t.Fatalf("second j: page %d offset %d, want page 1 offset 0", d.currentPage, d.halfPageOffset)
	}
	d.handleInput('k')
	if d.currentPage != 0 || d.halfPageOffset != 1 {
		t.Fatalf("k: page %d offset %d, want page 0 offset 1", d.currentPage, d.halfPageOffset)
	}
}

func TestSearchJumpsPushHistory(t *testing.T) {
	d := &DocumentViewer{textPages: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}}
	d.searchHits = []int{2, 7}
	d.jumpToHit() // fresh search from page 0 lands on the first hit
	if d.currentPage != 2 {
		t.Fatalf("first hit: currentPage = %d, want 2", d.currentPage)
	}
	d.nextSearchHit() // page 7
	d.nextSearchHit() // wraps to page 2
	if d.currentPage != 2 {
		t.Fatalf("after wrap: currentPage = %d, want 2", d.currentPage)
	}
	for _, want := range []int{7, 2, 0} {
		d.historyBack()
		if d.currentPage != want {
			t.Fatalf("historyBack: currentPage = %d, want %d", d.currentPage, want)
		}
	}
	d.historyForward()
	if d.currentPage != 2 {
		t.Fatalf("historyForward: currentPage = %d, want 2", d.currentPage)
	}
}

func TestSearchHitOnSamePagePushesNothing(t *testing.T) {
	d := &DocumentViewer{textPages: []int{0, 1, 2}}
	d.searchHits = []int{1}
	d.currentPage = 1
	d.nextSearchHit()
	if len(d.backStack) != 0 {
		t.Fatalf("backStack = %v, want empty", d.backStack)
	}
}

func TestGotoPushesHistory(t *testing.T) {
	d := &DocumentViewer{textPages: []int{0, 1, 2, 3, 4}}
	in := make(chan byte, 2)
	in <- '4'
	in <- 13 // Enter
	d.goToPage(in)
	if d.currentPage != 3 {
		t.Fatalf("goToPage: currentPage = %d, want 3", d.currentPage)
	}
	d.historyBack()
	if d.currentPage != 0 {
		t.Fatalf("historyBack after goto: currentPage = %d, want 0", d.currentPage)
	}
}

func TestHistoryKeys(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want byte
	}{
		{"ctrl+i as tab byte", "\x09", keyHistoryBack},
		{"ctrl+o control byte", "\x0f", keyHistoryForward},
		{"ctrl+i disambiguated CSI u", "\x1b[105;5u", keyHistoryBack},
		{"ctrl+o disambiguated CSI u", "\x1b[111;5u", keyHistoryForward},
		{"cmd+left", "\x1b[1;9D", keyHistoryBack},
		{"cmd+right", "\x1b[1;9C", keyHistoryForward},
		// Unmodified keys must keep their meanings: 'i' toggles dark mode and a
		// bare arrow pages — via its synthetic code, so overlays that accept
		// typed text can tell an arrow from a typed 'j'/'k'.
		{"plain i", "i", 'i'},
		{"plain o", "o", 'o'},
		{"esc disambiguated CSI u", "\x1b[27u", 27},
		{"ctrl+c disambiguated CSI u", "\x1b[99;5u", 3},
		{"up arrow", "\x1b[A", keyArrowPrev},
		{"left arrow", "\x1b[D", keyArrowPrev},
		{"down arrow", "\x1b[B", keyArrowNext},
		{"right arrow", "\x1b[C", keyArrowNext},
		{"shift+left arrow", "\x1b[1;2D", 'K'},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := feedKey(t, tc.in); got != tc.want {
				t.Errorf("readSingleChar(%q) = %#x, want %#x", tc.in, got, tc.want)
			}
		})
	}
}

// decodeKeys feeds in to readSingleChar through a pipe and returns the first
// n keys it decodes.
func decodeKeys(t *testing.T, d *DocumentViewer, in string, n int) []byte {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer r.Close()
	if _, err := w.WriteString(in); err != nil {
		t.Fatalf("write: %v", err)
	}
	w.Close()

	saved := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = saved }()

	var keys []byte
	for range n {
		keys = append(keys, d.readSingleChar())
	}
	return keys
}

// Replies to the startup queries arrive in the keystroke stream. They must
// reach the waiting query and never surface as keys, and the keypress after
// a reply must decode intact. Before the stdin reader owned the replies, a
// second reader took part of the cell-size reply, and the first key — or the
// ESC of an arrow, leaking '[' as a crop — completed the leftover sequence.
func TestTerminalRepliesAreNotKeys(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []byte
		cell [2]int // routed cell-size reply, zero if none
		apc  string // routed kitty graphics reply, "" if none
	}{
		{"cell size reply then j", "\x1b[6;60;24tj", []byte{'j'}, [2]int{60, 24}, ""},
		{"cell size reply then arrow", "\x1b[6;60;24t\x1b[B", []byte{keyArrowNext}, [2]int{60, 24}, ""},
		{"kitty probe reply then j", "\x1b_Gi=31;OK\x1b\\j", []byte{'j'}, [2]int{}, "i=31;OK"},
		{"kitty probe reply then arrow", "\x1b_Gi=31;OK\x1b\\\x1b[A", []byte{keyArrowPrev}, [2]int{}, "i=31;OK"},
		{"both replies then j", "\x1b[6;60;24t\x1b_Gi=31;OK\x1b\\j", []byte{'j'}, [2]int{60, 24}, "i=31;OK"},
		// ESC _ not followed by G is no reply: ESC, then the next key as typed.
		{"esc underscore then j", "\x1b_j", []byte{27, 'j'}, [2]int{}, ""},
		// A reply cut short by an ESC that is not ST: the key behind it survives.
		{"truncated kitty reply then arrow", "\x1b_Gi=31\x1b[B", []byte{keyArrowNext}, [2]int{}, ""},
		// A bare ESC must not take the ESC of the sequence after it.
		{"bare esc then cell size reply then j", "\x1b\x1b[6;60;24tj", []byte{27, 'j'}, [2]int{60, 24}, ""},
		{"bare esc then arrow", "\x1b\x1b[B", []byte{27, keyArrowNext}, [2]int{}, ""},
		{"esc esc then j", "\x1b\x1bj", []byte{27, 'j'}, [2]int{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &DocumentViewer{cellReply: make(chan [2]int, 1), apcReply: make(chan string, 1)}
			got := decodeKeys(t, d, tc.in, len(tc.want))
			if string(got) != string(tc.want) {
				t.Errorf("keys = %q, want %q", got, tc.want)
			}
			var cell [2]int
			select {
			case cell = <-d.cellReply:
			default:
			}
			if cell != tc.cell {
				t.Errorf("cell reply = %v, want %v", cell, tc.cell)
			}
			var apc string
			select {
			case apc = <-d.apcReply:
			default:
			}
			if apc != tc.apc {
				t.Errorf("kitty reply = %q, want %q", apc, tc.apc)
			}
		})
	}
}

// With no query channels (no reader running), replies are still swallowed.
func TestTerminalRepliesWithoutQuery(t *testing.T) {
	d := &DocumentViewer{}
	got := decodeKeys(t, d, "\x1b[6;60;24t\x1b_Gi=31;OK\x1b\\j", 1)
	if string(got) != "j" {
		t.Errorf("keys = %q, want %q", got, "j")
	}
}

// 'b' (back to the file picker) is unbound: leaving the viewer that way left
// its stdin reader running, and it took the first key typed in the picker.
func TestBDoesNotLeaveViewer(t *testing.T) {
	d := &DocumentViewer{textPages: []int{0, 1}}
	if action := d.handleInput('b'); action != 0 || d.wantBack {
		t.Errorf("handleInput('b') = %d, wantBack %v; want 0, false", action, d.wantBack)
	}
}

// After Run returns, the reader is still blocked in a read. It must exit with
// the key that read brings in, and leave later input to the next reader of
// stdin.
func TestStoppedReaderTakesOneKey(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer r.Close()
	saved := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = saved })

	d := &DocumentViewer{}
	stopChan := make(chan struct{})
	inputChan := d.startInputReader(stopChan)
	close(stopChan)
	w.WriteString("ab")
	w.Close() // end of input, so a reader that keeps going still stops
	exited := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-inputChan:
		case <-exited:
			t.Fatal("reader still running after stop and end of input")
		}
	}

	b := make([]byte, 1)
	if n, _ := r.Read(b); n != 1 || b[0] != 'b' {
		t.Errorf("next reader got %q, want %q", b[:n], "b")
	}
}
