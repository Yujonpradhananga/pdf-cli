package viewer

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/term"
)

func (d *DocumentViewer) getTerminalSize() (int, int) {
	// Try stdout first - it's connected to the correct PTY in Kitty splits
	if width, height, err := term.GetSize(int(os.Stdout.Fd())); err == nil && width > 0 && height > 0 {
		return width, height
	}
	// Fallback to /dev/tty
	if tty, err := os.OpenFile("/dev/tty", os.O_RDONLY, 0); err == nil {
		defer tty.Close()
		if width, height, err := term.GetSize(int(tty.Fd())); err == nil {
			return width, height
		}
	}
	return 80, 24 // Fallback default
}

// detecting Terminal
func (d *DocumentViewer) detectTerminalType() string {
	if termProgram := os.Getenv("TERM_PROGRAM"); termProgram != "" {
		switch termProgram {
		case "WezTerm":
			return "wezterm"
		case "ghostty":
			// Ghostty (and agterm, which embeds libghostty) implements the kitty
			// graphics protocol; treat as kitty so it gets the 300-DPI render path.
			return "kitty"
		case "iTerm.app":
			return "iterm2"
		case "Apple_Terminal":
			return "apple_terminal"
		}
	}
	if os.Getenv("KITTY_WINDOW_ID") != "" || os.Getenv("KITTY_PID") != "" {
		return "kitty"
	}
	term := os.Getenv("TERM")
	switch {
	case strings.Contains(term, "kitty"):
		return "kitty"
	case strings.Contains(term, "ghostty"):
		return "kitty" // kitty graphics protocol; check before the "xterm" case
	case strings.Contains(term, "foot"):
		return "foot"
	case strings.Contains(term, "alacritty"):
		return "alacritty"
	case strings.Contains(term, "wezterm"):
		return "wezterm"
	case strings.Contains(term, "xterm"):
		return "xterm"
	case strings.Contains(term, "tmux"):
		return "tmux"
	case strings.Contains(term, "screen"):
		return "screen"
	}
	return "unknown"
}

func (d *DocumentViewer) getTerminalCellSize() (float64, float64) {
	// Check if terminal dimensions changed (resolution/monitor switch)
	cols, rows := d.getTerminalSize()
	if cols != d.lastTermCols || rows != d.lastTermRows {
		// Terminal changed - invalidate cache and re-detect
		d.cellWidth = 0
		d.cellHeight = 0
		d.lastTermCols = cols
		d.lastTermRows = rows
	}

	// Use cached values if available
	if d.cellWidth > 0 && d.cellHeight > 0 {
		return d.cellWidth, d.cellHeight
	}

	// Detect and cache
	d.cellWidth, d.cellHeight = d.detectCellSize()
	return d.cellWidth, d.cellHeight
}

// refreshCellSize forces re-detection of cell size (useful after resolution change)
func (d *DocumentViewer) refreshCellSize() {
	d.cellWidth = 0
	d.cellHeight = 0
	d.lastTermCols = 0
	d.lastTermRows = 0
}

// detectCellSize detects cell size. The Kitty query needs the stdin reader
// running (see getKittyCellSize).
func (d *DocumentViewer) detectCellSize() (float64, float64) {
	// Check for environment variable override first (most reliable for multi-resolution)
	// Format: DOCVIEWER_CELL_SIZE=WxH (e.g., "12x26")
	if cellSize := os.Getenv("DOCVIEWER_CELL_SIZE"); cellSize != "" {
		var w, h float64
		if _, err := fmt.Sscanf(cellSize, "%fx%f", &w, &h); err == nil && w > 0 && h > 0 {
			return w, h
		}
	}

	// Try Kitty-specific query first (most accurate)
	if kw, kh := d.getKittyCellSize(); kw > 0 && kh > 0 {
		return kw, kh
	}

	// Try TIOCGWINSZ pixel size
	pixelWidth, pixelHeight := d.getTerminalPixelSize()
	charWidth, charHeight := d.getTerminalSize()

	if pixelWidth > 0 && pixelHeight > 0 && charWidth > 0 && charHeight > 0 {
		cellWidth := float64(pixelWidth) / float64(charWidth)
		cellHeight := float64(pixelHeight) / float64(charHeight)
		if cellWidth > 4 && cellHeight > 8 {
			return cellWidth, cellHeight
		}
	}

	// Fallback to hardcoded values
	termType := d.detectTerminalType()
	switch termType {
	case "kitty":
		return 18.0, 36.0
	case "foot":
		return 15.0, 25.0
	case "alacritty":
		return 14.0, 28.0
	case "wezterm":
		return 18.0, 36.0
	case "iterm2":
		return 16.0, 32.0
	case "xterm":
		return 7.0, 14.0
	default:
		return 15.0, 30.0
	}
}

func (d *DocumentViewer) getTerminalPixelSize() (int, int) {
	ws := struct {
		Row    uint16
		Col    uint16
		Xpixel uint16
		Ypixel uint16
	}{}

	// Try stdout first - correct PTY in Kitty splits
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL,
		uintptr(syscall.Stdout),
		uintptr(syscall.TIOCGWINSZ),
		uintptr(unsafe.Pointer(&ws)))

	if errno == 0 && ws.Xpixel > 0 && ws.Ypixel > 0 {
		return int(ws.Xpixel), int(ws.Ypixel)
	}

	// Fallback to /dev/tty
	tty, err := os.OpenFile("/dev/tty", os.O_RDONLY, 0)
	if err == nil {
		defer tty.Close()
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL,
			uintptr(tty.Fd()),
			uintptr(syscall.TIOCGWINSZ),
			uintptr(unsafe.Pointer(&ws)))

		if errno == 0 && ws.Xpixel > 0 && ws.Ypixel > 0 {
			return int(ws.Xpixel), int(ws.Ypixel)
		}
	}

	return 0, 0
}

// getKittyCellSize queries Kitty for actual cell size using escape sequence.
// The reply comes back through the stdin reader, which readSingleChar hands
// over on d.cellReply; with no reader running (cellReply nil) it does not ask.
func (d *DocumentViewer) getKittyCellSize() (float64, float64) {
	if d.detectTerminalType() != "kitty" || d.cellReply == nil {
		return 0, 0
	}

	// Drop a reply that arrived after an earlier query stopped waiting for it.
	select {
	case <-d.cellReply:
	default:
	}

	// Query cell size: CSI 16 t -> CSI 6 ; height ; width t
	os.Stdout.WriteString("\x1b[16t")

	select {
	case hw := <-d.cellReply:
		if cellHeight, cellWidth := hw[0], hw[1]; cellWidth > 0 && cellHeight > 0 {
			return float64(cellWidth), float64(cellHeight)
		}
	case <-time.After(100 * time.Millisecond):
		// Timeout - terminal didn't respond
	}

	return 0, 0
}

// silenceStderr redirects the process's standard error (fd 2) to /dev/null for
// the whole interactive session and returns a duplicate of the original fd plus
// the opened /dev/null handle so restoreStderr can put it back. go-fitz wraps
// MuPDF, whose C code writes PDF parser warnings ("syntax error", "N 0 R",
// "object in xref", ...) straight to fd 2 whenever it reads a damaged or
// partially written file — e.g. a PDF being rewritten by pdflatex. Those bytes
// bypass our synchronized-update frame and scatter across the screen. Nothing in
// this program writes anything meaningful to stderr, so silencing it for the
// session is safe; a panic in the main goroutine still shows its trace because
// restoreStderr runs as a deferred call before the runtime prints it. Returns
// (-1, nil) if redirection could not be set up, in which case restoreStderr is a
// no-op.
func silenceStderr() (int, *os.File) {
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return -1, nil
	}
	saved, err := syscall.Dup(2)
	if err != nil {
		devNull.Close()
		return -1, nil
	}
	if err := syscall.Dup2(int(devNull.Fd()), 2); err != nil {
		syscall.Close(saved)
		devNull.Close()
		return -1, nil
	}
	return saved, devNull
}

// restoreStderr reverses silenceStderr, reinstating the original fd 2.
func restoreStderr(saved int, devNull *os.File) {
	if saved >= 0 {
		syscall.Dup2(saved, 2)
		syscall.Close(saved)
	}
	if devNull != nil {
		devNull.Close()
	}
}

func (d *DocumentViewer) setRawMode() (*term.State, error) {
	oldState, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		return nil, err
	}
	d.oldState = oldState
	return oldState, nil
}

func (d *DocumentViewer) restoreTerminal(old *term.State) {
	if old != nil {
		term.Restore(int(os.Stdin.Fd()), old)
	}
}

// Synthetic key codes for the "uncrop" hotkeys (Cmd+Opt+[ / Cmd+Opt+] and
// their Shift variants), delivered via the Kitty keyboard protocol's CSI u
// encoding — Cmd (Super) has no legacy terminal representation, so these
// combos can only be recognized through that protocol. Values are outside
// any byte a real keypress or paste could plausibly produce.
const (
	keyUncropLeft   byte = 0xE0 // Cmd+Opt+[      — inverse of '['
	keyUncropRight  byte = 0xE1 // Cmd+Opt+]      — inverse of ']'
	keyUncropTop    byte = 0xE2 // Cmd+Opt+Shift+[ — inverse of '{'
	keyUncropBottom byte = 0xE3 // Cmd+Opt+Shift+] — inverse of '}'
)

// keyMouseAltClick is the synthetic key delivered when readSingleChar parses
// an SGR mouse report for an Opt(Alt)+left button press. The clicked cell is
// stored in d.mouseCol/d.mouseRow — a single returned byte can't carry
// coordinates, so the viewer fields are the side channel to handleAltClick.
const keyMouseAltClick byte = 0xE8

// keyMouseCtrlClick is the Ctrl+left press counterpart: follow the hyperlink
// under the click (see handleCtrlClick). Same cell side channel.
const keyMouseCtrlClick byte = 0xE9

// Plain arrows are delivered as synthetic keys rather than translated to
// 'j'/'k' here: modal overlays that accept typed text (the TOC picker) must
// tell an arrow from a typed letter. handleInput maps them onto the same
// paging actions the letters trigger.
const (
	keyArrowPrev byte = 0xEC // Up / Left
	keyArrowNext byte = 0xED // Down / Right
)

// Back/forward through the jump history. Ctrl+I / Ctrl+O are the primary keys:
// as plain control bytes nothing between the keyboard and here can claim them,
// and they sit left-to-right on the keyboard the way back and forward do. That
// is the opposite of vim's jumplist, where Ctrl+O goes back. Cmd+Left /
// Cmd+Right stay as an alias, but macOS and the terminal both bind Cmd+arrow
// (line start/end, tab switching), so the app may never see them. Modified
// arrows keep their CSI 1;mods A-D shape (unlike Cmd+letter combos, which need
// the CSI u encoding); Super contributes bit 8 of mods-1.
const (
	keyHistoryBack    byte = 0xEA // Ctrl+I / Tab, or Cmd+Left
	keyHistoryForward byte = 0xEB // Ctrl+O, or Cmd+Right
)

// parseKittyCSIU parses the parameter bytes of a Kitty keyboard protocol
// "CSI u" sequence (the part between "ESC [" and the final 'u', e.g. "91;11"
// or with the optional shifted-key/event-type suffixes "91:97;11:2") and
// returns the base key code and the raw (1-based) modifier value. Returns
// mods == 0 if no modifier field was present.
func parseKittyCSIU(params []byte) (key int, mods int) {
	fields := strings.Split(string(params), ";")
	if len(fields) == 0 {
		return 0, 0
	}
	key = firstIntField(fields[0])
	if len(fields) > 1 {
		mods = firstIntField(fields[1])
	}
	return key, mods
}

// parseSGRMouse parses the parameter bytes of an SGR mouse report (the part
// between "ESC [ <" and the final 'M'/'m', e.g. "8;42;17") and returns the
// button/modifier code and the 1-based cell column and row.
func parseSGRMouse(params []byte) (btn, col, row int, ok bool) {
	fields := strings.Split(string(params), ";")
	if len(fields) != 3 {
		return 0, 0, 0, false
	}
	btn = firstIntField(fields[0])
	col = firstIntField(fields[1])
	row = firstIntField(fields[2])
	return btn, col, row, col > 0 && row > 0
}

// firstIntField parses the leading decimal digits of s, stopping at the
// first ':' (which separates shifted-key/base-key or modifier/event-type
// sub-fields in the Kitty protocol).
func firstIntField(s string) int {
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return n
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// read fills the one-byte p with the next input byte: pushed-back bytes
// first, then stdin. Returns the count read, 0 at end of input.
func (d *DocumentViewer) read(p []byte) int {
	if len(d.unread) > 0 {
		p[0] = d.unread[0]
		d.unread = d.unread[1:]
		return 1
	}
	n, _ := os.Stdin.Read(p)
	return n
}

// pushBack returns bs to the front of the input, to be read again in order.
func (d *DocumentViewer) pushBack(bs ...byte) {
	d.unread = append(append([]byte(nil), bs...), d.unread...)
}

// readKittyReply consumes a kitty graphics reply whose "ESC _ G" introducer
// has been read, through its ST terminator (ESC \), and returns the text in
// between, e.g. "i=31;OK". An ESC that does not start ST cuts the reply short
// and is pushed back with the byte after it, so a key that follows decodes
// normally.
func (d *DocumentViewer) readKittyReply() (string, bool) {
	var body []byte
	b := make([]byte, 1)
	for {
		if d.read(b) != 1 {
			return "", false
		}
		if b[0] != 27 {
			if len(body) < 512 {
				body = append(body, b[0])
			}
			continue
		}
		if d.read(b) != 1 {
			return "", false
		}
		if b[0] == '\\' {
			return string(body), true
		}
		d.pushBack(27, b[0])
		return "", false
	}
}

func (d *DocumentViewer) readSingleChar() byte {
	buf := make([]byte, 1)
	b := make([]byte, 1)
	// Loop: mouse reports that carry no action (plain clicks, wheel, releases)
	// are consumed here and must not surface at all — even a synthetic 0 byte
	// would trigger a redraw per event, and a wheel gesture emits dozens.
	// Replies to terminal queries are consumed the same way.
	for {
		n := d.read(buf)
		if n == 0 {
			return 0
		}

		// Escape sequence handling. Arrow/function keys arrive in several shapes
		// depending on terminal and mode: CSI (ESC [ ... final), SS3 (ESC O final),
		// and with modifier params (ESC [ 1 ; 2 C). agterm/ghostty can use any of
		// these. The key robustness rule: once we see an escape sequence we consume
		// it WHOLE (up to its final byte 0x40-0x7E) and either map it to a known key
		// or swallow it. We must never let leftover bytes ('[', ']', 'C', 'D', ...)
		// flow back as commands, because those are destructive (crop / dark mode).
		if buf[0] != 27 {
			// Bytes >= 0x80 (pasted or IME-typed UTF-8) must not surface as
			// commands: they would forge the 0xE0-0xED synthetic keys.
			if buf[0] >= 0x80 {
				continue
			}
			switch buf[0] {
			case 0x09: // Tab == Ctrl+I
				return keyHistoryBack
			case 0x0F: // Ctrl+O
				return keyHistoryForward
			}
			return buf[0]
		}

		n = d.read(b)
		if n != 1 {
			return 27 // bare ESC
		}
		if b[0] == 27 {
			// A bare ESC, then another sequence: an arrow key, or a query
			// reply. Its ESC must start the next decode, or the rest of it
			// runs as commands ('[' crops). Anything else after the second
			// ESC decodes on its own, as when both ESCs were one key.
			if n = d.read(b); n == 1 {
				if b[0] == '[' || b[0] == 'O' || b[0] == '_' {
					d.pushBack(27, b[0])
				} else {
					d.pushBack(b[0])
				}
			}
			return 27
		}
		if b[0] == '_' {
			// APC: the kitty graphics reply ESC _ G ... ESC \ (see
			// probeKittyFileXfer). Consumed whole: its text must not run as
			// commands.
			if n = d.read(b); n != 1 {
				return 27
			}
			if b[0] != 'G' {
				d.pushBack(b[0])
				return 27
			}
			if body, ok := d.readKittyReply(); ok {
				select {
				case d.apcReply <- body:
				default:
				}
			}
			continue
		}
		if b[0] != '[' && b[0] != 'O' {
			return 27 // ESC + something else; don't leak it as a crop/dark command
		}

		// Collect parameter/intermediate bytes until the final byte.
		var params []byte
		var final byte
		for i := 0; i < 32; i++ {
			if n = d.read(b); n != 1 {
				break
			}
			if b[0] >= 0x40 && b[0] <= 0x7E { // final byte
				final = b[0]
				break
			}
			params = append(params, b[0])
		}

		// Arrow modifiers arrive as CSI 1 ; mods A-D, where mods-1 is a bit
		// set: 1 Shift, 2 Alt, 4 Ctrl, 8 Super (Cmd).
		shift, super := false, false
		for i := 0; i+1 < len(params); i++ {
			if params[i] == ';' {
				if modBits := firstIntField(string(params[i+1:])) - 1; modBits > 0 {
					shift = modBits&1 != 0
					super = modBits&8 != 0
				}
				break
			}
		}

		switch final {
		case 'A', 'D': // Up / Left -> previous page
			if super && final == 'D' { // Cmd+Left: history back
				return keyHistoryBack
			}
			if shift {
				return 'K'
			}
			return keyArrowPrev
		case 'B', 'C': // Down / Right -> next page
			if super && final == 'C' { // Cmd+Right: history forward
				return keyHistoryForward
			}
			if shift {
				return 'J'
			}
			return keyArrowNext
		case 'u': // Kitty keyboard protocol: CSI key ; modifiers u
			key, rawMods := parseKittyCSIU(params)
			// The disambiguate flag reports Esc as CSI 27 u rather than a bare
			// 0x1b; the TOC picker closes on it, so it must surface as a key.
			if key == 27 {
				return 27
			}
			if rawMods > 0 {
				const altSuper = 2 | 8 // Alt + Super (Cmd) bits, 0-based
				modBits := rawMods - 1
				// Ctrl+I collides with Tab and Ctrl+O with nothing, so the
				// disambiguate flag can report either one here instead of as
				// its control byte. Accept both encodings.
				if modBits&(1|2|4|8) == 4 {
					switch key {
					case 'i':
						return keyHistoryBack
					case 'o':
						return keyHistoryForward
					case 'c': // Ctrl+C, reported as CSI u under the same flag
						return 3
					}
				}
				if modBits&altSuper == altSuper {
					shiftHeld := modBits&1 != 0
					switch key {
					case '[':
						if shiftHeld {
							return keyUncropTop
						}
						return keyUncropLeft
					case ']':
						if shiftHeld {
							return keyUncropBottom
						}
						return keyUncropRight
					}
				}
			}
		case 'M', 'm': // mouse reports (enabled via ?1000h/?1006h in Run)
			if len(params) > 0 && params[0] == '<' {
				// SGR encoding: ESC [ < btn ; col ; row, final M=press m=release.
				// btn bits: low 2 = button (0=left), +4 shift, +8 alt, +16 ctrl,
				// +32 motion, 64/65 wheel. Only Opt+left (btn == 0|8) and
				// Ctrl+left (btn == 0|16; also 2|16 for terminals that apply the
				// macOS Ctrl+click -> secondary-click translation before
				// reporting) presses become keys; every other mouse event is
				// consumed silently.
				btn, col, row, ok := parseSGRMouse(params[1:])
				if ok && final == 'M' {
					var key byte
					switch btn {
					case 8:
						key = keyMouseAltClick
					case 16, 18:
						key = keyMouseCtrlClick
					}
					if key != 0 {
						d.mouseMu.Lock()
						d.mouseCol, d.mouseRow = col, row
						d.mouseMu.Unlock()
						return key
					}
				}
				continue
			}
			if final == 'M' && len(params) == 0 {
				// Legacy X10 mouse encoding (terminal ignored ?1006h): three raw
				// payload bytes follow the final 'M'; consume them so they can't
				// leak into the input stream as commands.
				for i := 0; i < 3; i++ {
					if n = d.read(b); n != 1 {
						break
					}
				}
				continue
			}
		case 't': // reply to the cell-size query: CSI 6 ; height ; width t
			if f := strings.Split(string(params), ";"); len(f) == 3 && f[0] == "6" {
				select {
				case d.cellReply <- [2]int{firstIntField(f[1]), firstIntField(f[2])}:
				default:
				}
				continue
			}
		}
		// Recognized escape sequence but not an arrow/known combo: swallow it.
		return 0
	}
}
