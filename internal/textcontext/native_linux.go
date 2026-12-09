//go:build linux

package textcontext

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"

	"github.com/trolleyman/ottoman/internal/api"
)

const accessible = "org.a11y.atspi.Accessible"
const textInterface = "org.a11y.atspi.Text"
const terminalRole = 60 // ATSPI_ROLE_TERMINAL

type reference struct {
	Bus  string
	Path dbus.ObjectPath
}
type atspi struct {
	window       int
	session, bus *dbus.Conn
	signals      chan *dbus.Signal
	focused      reference
	epoch        uint64
	searched     time.Time
}

func Native(ctx context.Context) (Backend, error) {
	session, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, err
	}
	var address string
	err = session.Object("org.a11y.Bus", "/org/a11y/bus").CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0).Store(&address)
	if err != nil {
		session.Close()
		return nil, err
	}
	bus, err := dbus.Connect(address)
	if err != nil {
		session.Close()
		return nil, err
	}
	a := &atspi{session: session, bus: bus, signals: make(chan *dbus.Signal, 256)}
	bus.Signal(a.signals)
	err = bus.AddMatchSignal(dbus.WithMatchInterface("org.a11y.atspi.Event.Object"), dbus.WithMatchMember("StateChanged"))
	if err == nil {
		err = bus.Object("org.a11y.atspi.Registry", "/org/a11y/atspi/registry").CallWithContext(ctx, "org.a11y.atspi.Registry.RegisterEvent", 0, "object:state-changed:focused", []string{}, "").Err
	}
	if err != nil {
		a.Close()
		return nil, err
	}
	return a, nil
}
func (a *atspi) Close() error                      { a.bus.RemoveSignal(a.signals); a.bus.Close(); return a.session.Close() }
func (a *atspi) object(r reference) dbus.BusObject { return a.bus.Object(r.Bus, r.Path) }
func (a *atspi) states(ctx context.Context, r reference) ([]uint32, error) {
	var states []uint32
	err := a.object(r).CallWithContext(ctx, accessible+".GetState", 0).Store(&states)
	return states, err
}
func state(v []uint32, bit uint) bool { return int(bit/32) < len(v) && v[bit/32]&(1<<(bit%32)) != 0 }

// Toolkits may retain FOCUSED on a control in an inactive window. Walk its
// parents and require ACTIVE on the owning window before exposing any text.
func (a *atspi) inActiveWindow(ctx context.Context, r reference) bool {
	seen := make(map[reference]bool)
	for depth := 0; depth < 64 && r.Bus != "" && !seen[r] && ctx.Err() == nil; depth++ {
		seen[r] = true
		states, err := a.states(ctx, r)
		if err != nil {
			return false
		}
		if state(states, 1) {
			return true
		} // ATSPI_STATE_ACTIVE
		var parent dbus.Variant
		if a.object(r).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, accessible, "Parent").Store(&parent) != nil {
			return false
		}
		if dbus.Store([]interface{}{parent.Value()}, &r) != nil {
			return false
		}
	}
	return false
}

func (a *atspi) locked(ctx context.Context) bool {
	var locked bool
	if a.session.Object("org.gnome.ScreenSaver", "/org/gnome/ScreenSaver").CallWithContext(ctx, "org.gnome.ScreenSaver.GetActive", 0).Store(&locked) == nil {
		return locked
	}
	// A session without an observable lock state is not safe to mirror.
	return true
}

// discover finds the focused editable control when no focus event has named
// it. Top-level windows that are not ACTIVE are pruned with their whole
// subtree: every query is a synchronous call into the owning application, and
// gnome-shell - the compositor itself - exposes ~2000 accessible nodes. Walking
// all of them once a second stalled the cursor and scrolling in a regular hitch.
func (a *atspi) discover(ctx context.Context) reference {
	type node struct {
		ref   reference
		depth int // 0 registry root, 1 application, 2 top-level window
	}
	queue := []node{{reference{"org.a11y.atspi.Registry", "/org/a11y/atspi/accessible/root"}, 0}}
	for count := 0; len(queue) > 0 && count < 2048 && ctx.Err() == nil; count++ {
		n := queue[0]
		queue = queue[1:]
		r := n.ref
		states, err := a.states(ctx, r)
		if err != nil {
			continue
		}
		if n.depth == 2 && !state(states, 1) { // ATSPI_STATE_ACTIVE
			continue
		}
		if state(states, 12) && a.inActiveWindow(ctx, r) {
			if state(states, 7) {
				return r
			} // Focus must be on an editable control or terminal, not its window.
			var role uint32
			if a.object(r).CallWithContext(ctx, accessible+".GetRole", 0).Store(&role) == nil && (role == 40 || role == terminalRole) {
				return r
			}
		}
		if r.Bus != "org.a11y.atspi.Registry" && r.Path == "/org/a11y/atspi/accessible/root" {
			// Chromium enables renderer accessibility when assistive clients query
			// relations. State/child queries alone can leave only a window skeleton.
			// Ask at the application root; do not read field names, values or attributes.
			_ = a.object(r).CallWithContext(ctx, accessible+".GetRelationSet", 0).Err
		}
		var children []reference
		if a.object(r).CallWithContext(ctx, accessible+".GetChildren", 0).Store(&children) == nil {
			for _, c := range children {
				queue = append(queue, node{c, n.depth + 1})
			}
		}
	}
	return reference{}
}
func (a *atspi) property(ctx context.Context, r reference, name string) (int, error) {
	var v dbus.Variant
	err := a.object(r).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, textInterface, name).Store(&v)
	n, ok := v.Value().(int32)
	if !ok && err == nil {
		return 0, ErrUnavailable
	}
	return int(n), err
}
func (a *atspi) Snapshot(ctx context.Context, window int) (Snapshot, error) {
	a.window = window
	for draining := true; draining; {
		select {
		case sig := <-a.signals:
			if sig.Name == "org.a11y.atspi.Event.Object.StateChanged" && len(sig.Body) >= 2 && sig.Body[0] == "focused" {
				a.epoch++
				if sig.Body[1] == int32(1) {
					a.focused = reference{sig.Sender, sig.Path}
				} else if a.focused.Path == sig.Path && a.focused.Bus == sig.Sender {
					a.focused = reference{}
				}
			}
		default:
			draining = false
		}
	}
	if a.locked(ctx) {
		a.focused = reference{}
		a.epoch++
		return Snapshot{Protected: true}, nil
	}
	if a.focused.Bus == "" {
		if time.Since(a.searched) < time.Second {
			return Snapshot{}, nil
		}
		a.searched = time.Now()
		a.focused = a.discover(ctx)
		a.epoch++
	}
	r := a.focused
	if r.Bus == "" {
		return Snapshot{}, nil
	}
	states, err := a.states(ctx, r)
	if err != nil || !state(states, 12) || !a.inActiveWindow(ctx, r) {
		a.focused = reference{}
		a.searched = time.Time{}
		return Snapshot{}, nil
	}
	var role uint32
	if err = a.object(r).CallWithContext(ctx, accessible+".GetRole", 0).Store(&role); err != nil {
		return Snapshot{}, err
	}
	if role == 40 { // ATSPI_ROLE_PASSWORD_TEXT: never call GetText or read selection.
		masked := Snapshot{Protected: true, Password: true, Identity: fmt.Sprintf("%s:%s:%d", r.Bus, r.Path, a.epoch)}
		if count, err := a.property(ctx, r, "CharacterCount"); err == nil && count >= 0 {
			count = min(4096, count)
			masked.MaskedLength = &count
		}
		// Discard even mask metadata if focus or lock state changed during the query.
		now, err := a.states(ctx, r)
		if err != nil || !state(now, 12) || !a.inActiveWindow(ctx, r) || a.locked(ctx) {
			return Snapshot{Protected: true}, nil
		}
		return masked, nil
	}
	terminal := role == terminalRole
	if (!state(states, 7) && !terminal) || !state(states, 8) || !state(states, 24) {
		// A focus event can identify a window before its renderer publishes the
		// focused input. Do not pin discovery to that non-editable object forever.
		a.focused = reference{}
		a.searched = time.Time{}
		return Snapshot{}, nil
	} // Terminals expose Text without ATSPI_STATE_EDITABLE.
	var interfaces []string
	if err = a.object(r).CallWithContext(ctx, accessible+".GetInterfaces", 0).Store(&interfaces); err != nil {
		return Snapshot{}, err
	}
	writable := false
	hasText := false
	for _, v := range interfaces {
		if v == textInterface {
			hasText = true
		}
		if v == "org.a11y.atspi.EditableText" {
			writable = true
		}
	}
	if !hasText {
		// Chromium can report a focused wrapper before its editable descendant
		// is ready. Re-discover instead of pinning that wrapper until refocus.
		a.focused = reference{}
		a.searched = time.Time{}
		return Snapshot{}, nil
	}
	count, err := a.property(ctx, r, "CharacterCount")
	if err != nil {
		return Snapshot{}, err
	}
	start, err := a.property(ctx, r, "CaretOffset")
	if err != nil || start < 0 || start > count {
		return Snapshot{}, ErrUnavailable
	}
	end := start
	var selections int32
	if a.object(r).CallWithContext(ctx, textInterface+".GetNSelections", 0).Store(&selections) == nil && selections > 0 {
		var x, y int32
		if a.object(r).CallWithContext(ctx, textInterface+".GetSelection", 0, int32(0)).Store(&x, &y) == nil {
			start = int(x)
			end = int(y)
		}
	}
	low := max(0, min(start, end)-window/2)
	high := min(count, low+window)
	low = max(0, high-window)
	if start < low || end < start || end > high {
		return Snapshot{}, nil
	} // Do not expose partial selections as editable ranges.
	var value string
	if err = a.object(r).CallWithContext(ctx, textInterface+".GetText", 0, int32(low), int32(high)).Store(&value); err != nil {
		return Snapshot{}, err
	}
	if terminal {
		// Screen-buffer offsets are not shell input offsets, even if the emulator
		// advertises EditableText. Keep all input and navigation as keystrokes.
		writable = false
	}
	if !terminal && strings.ContainsRune(value, '\ufffc') {
		value, start, end, err = a.expandRichText(ctx, r, value, low, start, end, window, 0)
		if err != nil {
			return Snapshot{}, err
		}
		// Expanded offsets belong to the preview, not EditableText. Injected
		// keystrokes preserve the editor's formatting and native selection.
		writable = false
	}
	var colors []api.TerminalColor
	if terminal {
		colors = a.terminalColors(ctx, r, low, value, count)
	}
	// Recheck privacy/focus after the read. Events racing this snapshot are handled next tick.
	now, err := a.states(ctx, r)
	if err != nil || !state(now, 12) || !a.inActiveWindow(ctx, r) || a.locked(ctx) {
		return Snapshot{}, ErrUnavailable
	}
	return Snapshot{Terminal: terminal, TerminalColors: colors, Identity: fmt.Sprintf("%s:%s:%d", r.Bus, r.Path, a.epoch), Value: value, Start: start, End: end, WindowStart: low, Available: true, Editable: writable, Multiline: terminal || state(states, 17)}, nil
}
func (a *atspi) Replace(ctx context.Context, expected Snapshot, e Edit) error {
	current, err := a.Snapshot(ctx, a.window)
	if err != nil || !sameSnapshot(current, expected) || !current.Editable {
		return ErrUnavailable
	}
	obj := a.object(a.focused)
	call := func(method string, args ...interface{}) error {
		var ok bool
		err := obj.CallWithContext(ctx, method, 0, args...).Store(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return ErrUnavailable
		}
		return nil
	}
	if e.SelectionOnly {
		if e.Start == e.End {
			return call(textInterface+".SetCaretOffset", int32(e.Start))
		}
		var n int32
		if err := obj.CallWithContext(ctx, textInterface+".GetNSelections", 0).Store(&n); err != nil {
			return err
		}
		if n > 0 {
			return call(textInterface+".SetSelection", int32(0), int32(e.Start), int32(e.End))
		}
		return call(textInterface+".AddSelection", int32(e.Start), int32(e.End))
	}
	if e.Start != e.End {
		if err := call("org.a11y.atspi.EditableText.DeleteText", int32(e.Start), int32(e.End)); err != nil {
			return err
		}
	}
	if e.Text != "" {
		if err := call("org.a11y.atspi.EditableText.InsertText", int32(e.Start), e.Text, int32(len(e.Text))); err != nil {
			return err
		}
	}
	return call(textInterface+".SetCaretOffset", int32(e.Start+len([]rune(e.Text))))
}

// Chromium exposes contenteditable paragraphs as embedded Hypertext objects.
// Read only those objects referenced by the focused text, with a shared bound
// on output size and recursion. Never replace the editor's formatted contents.
func (a *atspi) expandRichText(ctx context.Context, r reference, value string, low, start, end, limit, depth int) (string, int, int, error) {
	if depth > 16 || ctx.Err() != nil {
		return "", 0, 0, ErrUnavailable
	}
	var result []rune
	mappedStart, mappedEnd := start-low, end-low
	source := []rune(value)
	processed := 0
	previousParagraph := false
	for i, ch := range source {
		if len(result) >= limit {
			break
		}
		processed = i + 1
		piece := []rune{ch}
		childStart, childEnd := 0, 0
		childSelected := false
		if ch == '\ufffc' {
			var index int32
			if err := a.object(r).CallWithContext(ctx, "org.a11y.atspi.Hypertext.GetLinkIndex", 0, int32(low+i)).Store(&index); err != nil || index < 0 {
				return "", 0, 0, ErrUnavailable
			}
			var link reference
			if err := a.object(r).CallWithContext(ctx, "org.a11y.atspi.Hypertext.GetLink", 0, index).Store(&link); err != nil {
				return "", 0, 0, err
			}
			var child reference
			if err := a.object(link).CallWithContext(ctx, "org.a11y.atspi.Hyperlink.GetObject", 0, int32(0)).Store(&child); err != nil {
				return "", 0, 0, err
			}
			var role uint32
			if err := a.object(child).CallWithContext(ctx, accessible+".GetRole", 0).Store(&role); err != nil || role == 40 {
				return "", 0, 0, ErrUnavailable
			}
			// Adjacent paragraph objects do not necessarily include a literal
			// newline in Chromium's parent hypertext. Keep their line break,
			// including empty paragraphs; explicit parent newlines reset this.
			if role == 73 && previousParagraph {
				result = append(result, '\n')
			}
			previousParagraph = role == 73 // ATSPI_ROLE_PARAGRAPH
			count, err := a.property(ctx, child, "CharacterCount")
			if err != nil || count < 0 {
				return "", 0, 0, ErrUnavailable
			}
			count = min(count, limit-len(result))
			var text string
			if err := a.object(child).CallWithContext(ctx, textInterface+".GetText", 0, int32(0), int32(count)).Store(&text); err != nil {
				return "", 0, 0, err
			}
			caret, err := a.property(ctx, child, "CaretOffset")
			if err == nil {
				childStart, childEnd = max(0, min(count, caret)), max(0, min(count, caret))
			}
			var selections int32
			if a.object(child).CallWithContext(ctx, textInterface+".GetNSelections", 0).Store(&selections) == nil && selections > 0 {
				var x, y int32
				if a.object(child).CallWithContext(ctx, textInterface+".GetSelection", 0, int32(0)).Store(&x, &y) == nil {
					childStart, childEnd = int(x), int(y)
					childSelected = childStart != childEnd
				}
			}
			if strings.ContainsRune(text, '\ufffc') {
				text, childStart, childEnd, err = a.expandRichText(ctx, child, text, 0, childStart, childEnd, limit-len(result), depth+1)
				if err != nil {
					return "", 0, 0, err
				}
			}
			// Paragraph objects sometimes include their own terminal layout
			// newline (including an otherwise empty last paragraph). The parent
			// supplies the paragraph boundary, so retain only interior newlines.
			if role == 73 {
				text = strings.TrimSuffix(text, "\n")
				childStart = min(childStart, len([]rune(text)))
				childEnd = min(childEnd, len([]rune(text)))
			}
			piece = []rune(text)
		} else {
			previousParagraph = false
		}
		if start-low == i {
			mappedStart = len(result)
			if start == end || childSelected {
				mappedStart += childStart
			}
		}
		if end-low == i {
			mappedEnd = len(result)
			if start == end || childSelected {
				mappedEnd += childEnd
			}
		}
		result = append(result, piece...)
		if start-low == i+1 {
			mappedStart = len(result)
		}
		if end-low == i+1 {
			mappedEnd = len(result)
			// Chromium can mark an embedded object selected in the parent
			// while its child contains the exact, shorter selection endpoint.
			if childSelected {
				mappedEnd = len(result) - len(piece) + childEnd
			}
		}
	}
	if start-low > processed || end-low > processed || mappedStart < 0 || mappedEnd < mappedStart || mappedEnd > len(result) || len(result) > limit {
		return "", 0, 0, ErrUnavailable
	}
	return string(result), low + mappedStart, low + mappedEnd, nil
}

// Attribute runs are optional: emulators without colour metadata still provide
// a usable monochrome preview. Bound calls and validate colours at the source.
func (a *atspi) terminalColors(ctx context.Context, r reference, low int, value string, reportedCount int) []api.TerminalColor {
	// Text/caret offsets are characters, but VTE's attribute table and reported
	// CharacterCount use UTF-8 bytes. Read at most 64K focused-terminal characters
	// to establish the absolute byte base when the requested window starts later.
	high := low + utf8.RuneCountInString(value)
	complete := ""
	if low == 0 && (len(value) == reportedCount || utf8.RuneCountInString(value) == reportedCount) {
		complete = value
	} else if reportedCount > 0 && reportedCount <= 65536 {
		if a.object(r).CallWithContext(ctx, textInterface+".GetText", 0, int32(0), int32(reportedCount)).Store(&complete) != nil {
			return nil
		}
	}
	var bytes []int
	if complete != "" && len(complete) == reportedCount && utf8.RuneCountInString(complete) != reportedCount {
		chars := []rune(complete)
		if low < 0 || high > len(chars) || string(chars[low:high]) != value {
			return nil
		}
		for offset := range complete {
			bytes = append(bytes, offset)
		}
		bytes = append(bytes, len(complete))
	}
	rawLow, rawHigh := low, high
	if bytes != nil {
		rawLow, rawHigh = bytes[low], bytes[high]
	}
	toCharacter := func(offset int) int {
		if bytes == nil {
			return offset
		}
		return sort.SearchInts(bytes, offset)
	}
	var runs []api.TerminalColor
	inclusive, checked := false, false
	for offset, calls := rawHigh-1, 0; offset >= rawLow && calls < 64; calls++ {
		var attrs map[string]string
		var start, end int32
		if a.object(r).CallWithContext(ctx, textInterface+".GetAttributeRun", 0, int32(offset), true).Store(&attrs, &start, &end) != nil {
			break
		}
		// VTE's end points at the last byte in the run. Querying that endpoint
		// returns the same run; conforming exclusive-end providers return the next.
		if !checked && start >= 0 && end >= start && int(end) < reportedCount {
			var edge map[string]string
			var edgeStart, edgeEnd int32
			if a.object(r).CallWithContext(ctx, textInterface+".GetAttributeRun", 0, end, true).Store(&edge, &edgeStart, &edgeEnd) == nil {
				inclusive = start == edgeStart && end == edgeEnd && maps.Equal(attrs, edge)
				checked = true
			}
		}
		if inclusive && complete == "" {
			return nil
		} // Cannot safely map an unbounded byte prefix.
		last := int(end)
		if inclusive {
			last++
		}
		if start < 0 || last <= int(start) || int(start) > offset || last <= offset {
			offset--
			continue
		}
		left, right := max(rawLow, int(start)), min(rawHigh, last)
		if color, ok := terminalColor(attrs["fg-color"]); ok && right > left {
			runs = append(runs, api.TerminalColor{Start: toCharacter(left), End: toCharacter(right), Color: color})
		}
		offset = int(start) - 1
	}
	return runs
}

// GTK/ATK exposes 16-bit RGB components; other providers use 8-bit values.
func terminalColor(value string) (string, bool) {
	parts := strings.Split(value, ",")
	if len(parts) != 3 {
		return "", false
	}
	rgb := [3]int{}
	wide := false
	for i, part := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n < 0 || n > 65535 {
			return "", false
		}
		rgb[i] = n
		wide = wide || n > 255
	}
	if wide {
		for i := range rgb {
			rgb[i] = (rgb[i] + 128) / 257
		}
	}
	return fmt.Sprintf("#%02x%02x%02x", rgb[0], rgb[1], rgb[2]), true
}
