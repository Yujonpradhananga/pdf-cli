package viewer

import (
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestClearKittyGraphicsDeletesOwnedPlacements(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer r.Close()

	saved := os.Stdout
	os.Stdout = w
	d := &DocumentViewer{lastKittyImageID: 41, flashRuleID: 42}
	d.clearKittyGraphics()
	os.Stdout = saved
	if err := w.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	for _, id := range []string{"i=41", "i=42"} {
		if !strings.Contains(string(out), id) {
			t.Errorf("cleanup output %q does not delete %s", out, id)
		}
	}
	if d.lastKittyImageID != 0 || d.flashRuleID != 0 {
		t.Errorf("ids after cleanup: page=%d rule=%d, want both zero",
			d.lastKittyImageID, d.flashRuleID)
	}
}

func TestKittyReplyOK(t *testing.T) {
	cases := []struct {
		body     string
		ok, mine bool
	}{
		{"i=31;OK", true, true},
		{"i=31,p=2;OK", true, true},
		{"i=31;ENOENT:file not found", false, true},
		{"i=310;OK", false, false},
		{"i=7;OK", false, false},
		{"", false, false},
	}
	for _, tc := range cases {
		ok, mine := kittyReplyOK(tc.body, 31)
		if ok != tc.ok || mine != tc.mine {
			t.Errorf("kittyReplyOK(%q, 31) = %v, %v; want %v, %v", tc.body, ok, mine, tc.ok, tc.mine)
		}
	}
}

// captureQueries points stdout at a pipe and calls answer with everything
// written to it, so a test can play the terminal answering a query.
func captureQueries(t *testing.T, answer func(out string)) func() {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	saved := os.Stdout
	os.Stdout = w
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		var acc string
		for {
			n, err := r.Read(buf)
			if n > 0 {
				acc += string(buf[:n])
				answer(acc)
			}
			if err != nil {
				return
			}
		}
	}()
	return func() {
		os.Stdout = saved
		w.Close()
		<-done
		r.Close()
	}
}

func TestGetKittyCellSizeReadsReplyFromReader(t *testing.T) {
	t.Setenv("TERM_PROGRAM", "ghostty")
	d := &DocumentViewer{cellReply: make(chan [2]int, 1)}
	d.cellReply <- [2]int{99, 99} // stale reply from an earlier query that timed out
	var once sync.Once
	restore := captureQueries(t, func(out string) {
		if strings.Contains(out, "\x1b[16t") {
			once.Do(func() { d.cellReply <- [2]int{60, 24} })
		}
	})
	w, h := d.getKittyCellSize()
	restore()
	if w != 24 || h != 60 {
		t.Errorf("getKittyCellSize = %vx%v, want 24x60", w, h)
	}
}

func TestProbeKittyFileXferMatchesItsOwnReply(t *testing.T) {
	idRe := regexp.MustCompile(`a=q,f=100,t=f,i=(\d+);`)
	for _, tc := range []struct {
		name  string
		reply string // %s is the probe's image id
		want  bool
	}{
		{"own OK", "i=%s;OK", true},
		{"own error", "i=%s;EBADF:cannot open", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := make(chan string, 2)
			var once sync.Once
			restore := captureQueries(t, func(out string) {
				if m := idRe.FindStringSubmatch(out); m != nil {
					once.Do(func() {
						replies <- "i=1;OK" // another image's reply comes first
						replies <- strings.Replace(tc.reply, "%s", m[1], 1)
					})
				}
			})
			got := probeKittyFileXfer(t.TempDir(), replies)
			restore()
			if got != tc.want {
				t.Errorf("probeKittyFileXfer = %v, want %v", got, tc.want)
			}
		})
	}
}

// fakeTerminal points stdin and stdout at pipes: stdin starts with typeahead,
// and each startup query written to stdout is answered on stdin, behind
// whatever is already queued there. The returned stop ends the input stream;
// stdin and stdout are restored at the end of the test, once the caller has
// seen the reader goroutine exit (it reads os.Stdin until then).
func fakeTerminal(t *testing.T, typeahead string) (stop func()) {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	inW.WriteString(typeahead)
	savedIn, savedOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	t.Cleanup(func() { os.Stdin, os.Stdout = savedIn, savedOut })
	idRe := regexp.MustCompile(`a=q,f=100,t=f,i=(\d+);`)
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		var out string
		for {
			n, err := outR.Read(buf)
			out += string(buf[:n])
			for {
				if i := strings.Index(out, "\x1b[16t"); i >= 0 {
					inW.WriteString("\x1b[6;60;24t")
					out = out[i+len("\x1b[16t"):]
				} else if m := idRe.FindStringSubmatchIndex(out); m != nil {
					inW.WriteString("\x1b_Gi=" + out[m[2]:m[3]] + ";OK\x1b\\")
					out = out[m[1]:]
				} else {
					break
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return func() {
		outW.Close()
		<-done
		inW.Close()
	}
}

// Keys typed before the startup queries are answered sit ahead of the
// replies in the input. The reader must hand them over without waiting for
// the main loop, which is busy waiting for the replies, so both queries get
// their answers, and every key still arrives afterwards in order.
func TestStartupQueriesSurviveTypeahead(t *testing.T) {
	t.Setenv("TERM_PROGRAM", "ghostty")
	t.Setenv("DOCVIEWER_CELL_SIZE", "")
	for _, tc := range []struct {
		name, typeahead string
		keys            []byte
	}{
		{"none", "", nil},
		{"one key", "j", []byte("j")},
		{"two keys", "jj", []byte("jj")},
		{"two arrows", "\x1b[B\x1b[B", []byte{keyArrowNext, keyArrowNext}},
		{"held key", strings.Repeat("j", 40), []byte(strings.Repeat("j", 40))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stopTerm := fakeTerminal(t, tc.typeahead)
			d := &DocumentViewer{}
			stopChan := make(chan struct{})
			inputChan := d.startInputReader(stopChan)

			w, h := d.getKittyCellSize()
			ok := probeKittyFileXfer(t.TempDir(), d.apcReply)

			var keys []byte
			timeout := time.After(time.Second)
			for len(keys) < len(tc.keys) {
				select {
				case k := <-inputChan:
					keys = append(keys, k)
				case <-timeout:
					t.Fatalf("keys after the queries = %q, want %q", keys, tc.keys)
				}
			}
			close(stopChan)
			stopTerm()
			for range inputChan { // the reader exits at end of input
			}

			if w != 24 || h != 60 {
				t.Errorf("cell size = %vx%v, want 24x60", w, h)
			}
			if !ok {
				t.Errorf("t=f probe failed")
			}
			if string(keys) != string(tc.keys) {
				t.Errorf("keys = %q, want %q", keys, tc.keys)
			}
		})
	}
}
