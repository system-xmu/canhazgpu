package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/fatih/color"
	"github.com/mattn/go-runewidth"
)

var errPickerCancelled = errors.New("cancelled")

type pickerKey int

const (
	keyUnknown pickerKey = iota
	keyUp
	keyDown
	keyHome
	keyEnd
	keySpace
	keyToggleAll
	keyResetDefault
	keyEnter
	keyCancel
)

// pickerItem represents one selectable row in the multi-select prompt.
type pickerItem struct {
	ID              string
	Label           string
	Badge           string
	Hint            string
	Selected        bool
	DefaultSelected bool
}

type multiSelectModel struct {
	Title       string
	Subtitle    string
	Items       []pickerItem
	Cursor      int
	Warning     string
	RequireOne  bool
	Width       int
	UseColor    bool
	Done        bool
	Cancelled   bool
	prevLines   int
	initialized bool
}

func newMultiSelectModel(title, subtitle string, items []pickerItem, width int, useColor bool) *multiSelectModel {
	cp := make([]pickerItem, len(items))
	copy(cp, items)
	if width <= 0 {
		width = 80
	}
	return &multiSelectModel{
		Title:      title,
		Subtitle:   subtitle,
		Items:      cp,
		RequireOne: true,
		Width:      width,
		UseColor:   useColor,
	}
}

func (m *multiSelectModel) selectedCount() int {
	n := 0
	for _, it := range m.Items {
		if it.Selected {
			n++
		}
	}
	return n
}

func (m *multiSelectModel) selectedIDs() []string {
	var ids []string
	for _, it := range m.Items {
		if it.Selected {
			ids = append(ids, it.ID)
		}
	}
	return ids
}

func (m *multiSelectModel) selectedLabels() []string {
	var labels []string
	for _, it := range m.Items {
		if it.Selected {
			labels = append(labels, it.Label)
		}
	}
	return labels
}

// handleKey updates model state for one keypress. Returns true when finished.
func (m *multiSelectModel) handleKey(k pickerKey) bool {
	if len(m.Items) == 0 {
		m.Cancelled = true
		m.Done = true
		return true
	}

	m.Warning = ""
	switch k {
	case keyUp:
		m.Cursor = (m.Cursor - 1 + len(m.Items)) % len(m.Items)
	case keyDown:
		m.Cursor = (m.Cursor + 1) % len(m.Items)
	case keyHome:
		m.Cursor = 0
	case keyEnd:
		m.Cursor = len(m.Items) - 1
	case keySpace:
		m.Items[m.Cursor].Selected = !m.Items[m.Cursor].Selected
	case keyToggleAll:
		selectAll := m.selectedCount() < len(m.Items)
		for i := range m.Items {
			m.Items[i].Selected = selectAll
		}
	case keyResetDefault:
		for i := range m.Items {
			m.Items[i].Selected = m.Items[i].DefaultSelected
		}
	case keyEnter:
		if m.RequireOne && m.selectedCount() == 0 {
			m.Warning = "Select at least one CLI with Space, or press Esc to cancel"
			return false
		}
		m.Done = true
		return true
	case keyCancel:
		m.Cancelled = true
		m.Done = true
		return true
	}
	return false
}

func (m *multiSelectModel) renderLines() []string {
	bar := m.style("│", color.FgHiBlack)
	maxCols := m.Width - 1
	if maxCols < 20 {
		maxCols = 20
	}

	if m.Done {
		if m.Cancelled {
			icon := m.style("■", color.FgRed)
			return []string{
				truncateVisible(fmt.Sprintf("%s  %s", icon, m.style("Cancelled.", color.FgRed)), maxCols),
			}
		}
		icon := m.style("◇", color.FgGreen)
		summary := strings.Join(m.selectedLabels(), ", ")
		return []string{
			truncateVisible(fmt.Sprintf("%s  %s: %s", icon, m.Title, m.style(summary, color.FgCyan)), maxCols),
		}
	}

	var lines []string
	// Header (clack / npx skills style)
	lines = append(lines, truncateVisible(fmt.Sprintf("%s  %s", m.style("◆", color.FgCyan), m.style(m.Title, color.Bold)), maxCols))
	if m.Subtitle != "" {
		lines = append(lines, truncateVisible(fmt.Sprintf("%s  %s", bar, m.style(m.Subtitle, color.FgHiBlack)), maxCols))
	}

	labelWidth := 0
	badgeWidth := 0
	for _, it := range m.Items {
		if w := runewidth.StringWidth(it.Label); w > labelWidth {
			labelWidth = w
		}
		if w := runewidth.StringWidth(it.Badge); w > badgeWidth {
			badgeWidth = w
		}
	}

	for i, it := range m.Items {
		active := i == m.Cursor
		var check string
		if it.Selected {
			check = m.style("●", color.FgGreen)
		} else if active {
			check = m.style("○", color.FgCyan)
		} else {
			check = m.style("○", color.FgHiBlack)
		}

		pointer := " "
		if active {
			pointer = m.style("›", color.FgCyan)
		}

		paddedLabel := padRightVisible(it.Label, labelWidth)
		if active {
			paddedLabel = m.style(paddedLabel, color.Bold, color.FgCyan)
		} else if it.Selected {
			paddedLabel = m.style(paddedLabel, color.Bold)
		}

		badgeText := padRightVisible(it.Badge, badgeWidth)
		switch it.Badge {
		case "configured":
			badgeText = m.style(badgeText, color.FgGreen)
		case "outdated":
			badgeText = m.style(badgeText, color.FgYellow)
		case "not-configured":
			badgeText = m.style(badgeText, color.FgCyan)
		default:
			badgeText = m.style(badgeText, color.FgHiBlack)
		}

		row := fmt.Sprintf("%s %s %s %s  %s", bar, pointer, check, paddedLabel, badgeText)
		if it.Hint != "" {
			row += "  " + m.style(it.Hint, color.FgHiBlack)
		}
		lines = append(lines, truncateVisible(row, maxCols))
	}

	footerPrefix := m.style("└", color.FgHiBlack)
	if m.Warning != "" {
		lines = append(lines, truncateVisible(fmt.Sprintf("%s  %s", m.style("▲", color.FgYellow), m.style(m.Warning, color.FgYellow)), maxCols))
	} else {
		footer := fmt.Sprintf("%d/%d selected · ↑/↓ move · Space toggle · a all · Enter confirm · Esc cancel",
			m.selectedCount(), len(m.Items))
		lines = append(lines, truncateVisible(fmt.Sprintf("%s  %s", footerPrefix, m.style(footer, color.FgHiBlack)), maxCols))
	}

	return lines
}

func (m *multiSelectModel) draw(w io.Writer) {
	lines := m.renderLines()
	var b strings.Builder
	if m.initialized && m.prevLines > 0 {
		if m.prevLines > 1 {
			fmt.Fprintf(&b, "\x1b[%dA", m.prevLines-1)
		}
		b.WriteString("\r\x1b[J")
	}
	for i, line := range lines {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(line)
	}
	if m.Done {
		b.WriteString("\r\n")
	}
	_, _ = io.WriteString(w, b.String())
	m.prevLines = len(lines)
	m.initialized = true
}

func (m *multiSelectModel) style(text string, attrs ...color.Attribute) string {
	if !m.UseColor {
		return text
	}
	c := color.New(attrs...)
	c.EnableColor()
	return c.Sprint(text)
}

func padRightVisible(s string, width int) string {
	w := runewidth.StringWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

// truncateVisible truncates an ANSI-colored string to at most maxCols visible columns,
// appending a reset sequence if ANSI escapes were opened.
func truncateVisible(s string, maxCols int) string {
	if maxCols <= 0 {
		return ""
	}
	var out strings.Builder
	cols := 0
	inEscape := false
	hasANSI := false
	runes := []rune(s)

	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if inEscape {
			out.WriteRune(r)
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
				inEscape = false
			}
			continue
		}
		if r == '\x1b' && i+1 < len(runes) && runes[i+1] == '[' {
			inEscape = true
			hasANSI = true
			out.WriteRune(r)
			continue
		}
		rw := runewidth.RuneWidth(r)
		if cols+rw > maxCols {
			if maxCols >= 1 && cols < maxCols {
				out.WriteRune('…')
			}
			break
		}
		out.WriteRune(r)
		cols += rw
	}
	if hasANSI {
		out.WriteString("\x1b[0m")
	}
	return out.String()
}

func readKeyFromReader(r io.Reader, fd int) (pickerKey, error) {
	var b [1]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return keyCancel, err
	}
	switch b[0] {
	case '\r', '\n':
		return keyEnter, nil
	case ' ':
		return keySpace, nil
	case 'k', 'K':
		return keyUp, nil
	case 'j', 'J':
		return keyDown, nil
	case 'g':
		return keyHome, nil
	case 'G':
		return keyEnd, nil
	case 'a', 'A':
		return keyToggleAll, nil
	case 'd', 'D':
		return keyResetDefault, nil
	case 'q', 'Q', 0x03: // q or Ctrl+C
		return keyCancel, nil
	case 0x1b: // ESC or CSI/SS3 escape sequence
		if !pollReadable(fd, 25) {
			return keyCancel, nil
		}
		var next [1]byte
		if _, err := io.ReadFull(r, next[:]); err != nil {
			return keyCancel, nil
		}
		if next[0] != '[' && next[0] != 'O' {
			return keyUnknown, nil
		}
		if !pollReadable(fd, 25) {
			return keyUnknown, nil
		}
		var code [1]byte
		if _, err := io.ReadFull(r, code[:]); err != nil {
			return keyUnknown, nil
		}
		switch code[0] {
		case 'A':
			return keyUp, nil
		case 'B':
			return keyDown, nil
		case 'H':
			return keyHome, nil
		case 'F':
			return keyEnd, nil
		case '1', '7': // Home sequence like ESC[1~
			drainCSI(r, fd)
			return keyHome, nil
		case '4', '8': // End sequence like ESC[4~
			drainCSI(r, fd)
			return keyEnd, nil
		default:
			if code[0] >= '0' && code[0] <= '9' {
				drainCSI(r, fd)
			}
			return keyUnknown, nil
		}
	default:
		return keyUnknown, nil
	}
}

func drainCSI(r io.Reader, fd int) {
	var b [1]byte
	for i := 0; i < 8 && pollReadable(fd, 10); i++ {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return
		}
		if (b[0] >= '@' && b[0] <= '~') || b[0] == '~' {
			return
		}
	}
}

func isInteractiveTTY(in io.Reader, out io.Writer) bool {
	inFile, okIn := in.(*os.File)
	outFile, okOut := out.(*os.File)
	if !okIn || !okOut {
		return false
	}
	return isInteractiveFile(inFile) && isInteractiveFile(outFile)
}

func runMultiSelect(in io.Reader, out io.Writer, title, subtitle string, items []pickerItem) ([]string, error) {
	inFile, okIn := in.(*os.File)
	outFile, okOut := out.(*os.File)
	if !okIn || !okOut {
		return nil, errors.New("interactive picker requires terminal files")
	}

	inFD := int(inFile.Fd())
	outFD := int(outFile.Fd())

	restore, err := enterRawMode(inFD)
	if err != nil {
		return nil, err
	}
	defer restore()

	// Hide cursor while interactive prompt is active; always restore on exit.
	_, _ = io.WriteString(out, "\x1b[?25l")
	defer func() {
		_, _ = io.WriteString(out, "\x1b[?25h")
	}()

	useColor := !color.NoColor && os.Getenv("NO_COLOR") == ""
	model := newMultiSelectModel(title, subtitle, items, terminalWidth(outFD), useColor)
	model.draw(out)

	for {
		k, err := readKeyFromReader(inFile, inFD)
		if err != nil {
			model.Cancelled = true
			model.Done = true
			model.draw(out)
			return nil, errPickerCancelled
		}
		done := model.handleKey(k)
		model.draw(out)
		if done {
			if model.Cancelled {
				return nil, errPickerCancelled
			}
			return model.selectedIDs(), nil
		}
	}
}

func shortenHomePath(path, home string) string {
	if home == "" {
		return path
	}
	cleanHome := strings.TrimRight(home, "/")
	if path == cleanHome {
		return "~"
	}
	if strings.HasPrefix(path, cleanHome+"/") {
		return "~" + path[len(cleanHome):]
	}
	return path
}
