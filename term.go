package main

import (
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// style 是最小化的 ANSI 256 色样式（不查询终端，不会阻塞）。
type style struct {
	fg   string
	bg   string
	bold bool
}

func (s style) Bold(v bool) style {
	s.bold = v
	return s
}

func (s style) Render(text string) string {
	if text == "" {
		return ""
	}
	if s.fg == "" && s.bg == "" && !s.bold {
		return text
	}
	var b strings.Builder
	b.WriteString("\x1b[0")
	if s.bold {
		b.WriteString(";1")
	}
	if s.fg != "" {
		b.WriteString(";38;5;")
		b.WriteString(s.fg)
	}
	if s.bg != "" {
		b.WriteString(";48;5;")
		b.WriteString(s.bg)
	}
	b.WriteString("m")
	b.WriteString(text)
	b.WriteString("\x1b[0m")
	return b.String()
}

type keyKind int

const (
	keyRune keyKind = iota
	keyUp
	keyDown
	keyLeft
	keyRight
	keyPgUp
	keyPgDown
	keyHome
	keyEnd
	keyEnter
	keyEsc
	keyBackspace
	keyCtrlC
)

type keyEvent struct {
	kind keyKind
	r    rune
}

// runTUI 进入备用屏幕与 raw 模式，运行事件循环，退出时恢复终端。
func runTUI(c *Collector, interval time.Duration, version string) error {
	// 忽略作业控制信号：被 timeout/脚本包装时进程可能不在前台进程组，
	// 此时修改终端属性会收到 SIGTTOU 而被挂起。
	signal.Ignore(syscall.SIGTTOU, syscall.SIGTTIN)

	inFd := int(os.Stdin.Fd())
	outFd := int(os.Stdout.Fd())

	oldState, err := term.MakeRaw(inFd)
	if err != nil {
		return err
	}
	defer term.Restore(inFd, oldState)

	// 进入备用屏幕、隐藏光标、清屏
	_, _ = io.WriteString(os.Stdout, "\x1b[?1049h\x1b[?25l\x1b[2J\x1b[H")
	defer func() {
		_, _ = io.WriteString(os.Stdout, "\x1b[0m\x1b[?25h\x1b[?1049l")
	}()

	w, h, err := term.GetSize(outFd)
	if err != nil || w <= 0 || h <= 0 {
		w, h = 100, 30
	}

	m := NewModel(c, interval, version)
	m.handleResize(w, h)

	// 首帧：留一点时间让 Prime 之后的差值有数据
	time.Sleep(200 * time.Millisecond)
	if snap, err := c.Collect(); err == nil {
		m.applySnapshot(snap, c.History())
	} else {
		m.err = err
	}
	m.draw(os.Stdout)

	keys := make(chan keyEvent, 16)
	go readKeys(inFd, keys)

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case ev := <-keys:
			if m.handleKey(ev) {
				return nil
			}
			m.draw(os.Stdout)

		case <-winch:
			if nw, nh, err := term.GetSize(outFd); err == nil && nw > 0 && nh > 0 {
				m.handleResize(nw, nh)
				m.draw(os.Stdout)
			}

		case <-sigCh:
			return nil

		case <-ticker.C:
			if snap, err := c.Collect(); err == nil {
				m.applySnapshot(snap, c.History())
			} else {
				m.err = err
			}
			m.draw(os.Stdout)
		}
	}
}

// draw 全量重绘：光标归位，逐行清空后写入，最后清除下方残留。
func (m *Model) draw(w io.Writer) {
	view := m.View()
	var b strings.Builder
	b.WriteString("\x1b[H")
	lines := strings.Split(view, "\n")
	for i, line := range lines {
		b.WriteString("\x1b[2K")
		b.WriteString(line)
		if i < len(lines)-1 {
			b.WriteString("\r\n")
		}
	}
	b.WriteString("\x1b[J")
	_, _ = io.WriteString(w, b.String())
}

// readKeys 持续读取标准输入并解析按键事件。
func readKeys(fd int, out chan<- keyEvent) {
	buf := make([]byte, 128)
	for {
		n, err := unix.Read(fd, buf)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return
		}
		if n <= 0 {
			return
		}
		chunk := append([]byte(nil), buf[:n]...)

		// ESC 开头的序列可能被拆成多次读取，短暂等待补全后续字节
		if chunk[0] == 0x1b && n == 1 {
			more := make([]byte, 64)
			for {
				r, err := selectRead(fd, more, 20)
				if err != nil || r <= 0 {
					break
				}
				chunk = append(chunk, more[:r]...)
				if len(chunk) >= 8 {
					break
				}
			}
		}

		for _, ev := range parseKeys(chunk) {
			out <- ev
		}
	}
}

// selectRead 在 timeoutMs 内等待可读后再读取。
func selectRead(fd int, buf []byte, timeoutMs int) (int, error) {
	var fds unix.FdSet
	fds.Set(fd)
	tv := unix.NsecToTimeval(int64(timeoutMs) * int64(time.Millisecond))
	n, err := unix.Select(fd+1, &fds, nil, nil, &tv)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, nil
	}
	return unix.Read(fd, buf)
}

func isCSIFinal(b byte) bool {
	return b >= 0x40 && b <= 0x7e
}

func mapSeq(seq string) (keyEvent, bool) {
	switch seq {
	case "\x1b[A", "\x1bOA":
		return keyEvent{kind: keyUp}, true
	case "\x1b[B", "\x1bOB":
		return keyEvent{kind: keyDown}, true
	case "\x1b[D", "\x1bOD":
		return keyEvent{kind: keyLeft}, true
	case "\x1b[C", "\x1bOC":
		return keyEvent{kind: keyRight}, true
	case "\x1b[5~":
		return keyEvent{kind: keyPgUp}, true
	case "\x1b[6~":
		return keyEvent{kind: keyPgDown}, true
	case "\x1b[H", "\x1b[1~", "\x1bOH", "\x1b[7~":
		return keyEvent{kind: keyHome}, true
	case "\x1b[F", "\x1b[4~", "\x1bOF", "\x1b[8~":
		return keyEvent{kind: keyEnd}, true
	}
	return keyEvent{}, false
}

// parseKeys 解析一次读取到的字节为按键事件。
func parseKeys(data []byte) []keyEvent {
	var out []keyEvent
	i := 0
	for i < len(data) {
		b := data[i]
		switch {
		case b == 0x1b:
			rest := data[i:]
			if len(rest) >= 2 && (rest[1] == '[' || rest[1] == 'O') {
				end := 2
				for end < len(rest) && !isCSIFinal(rest[end]) {
					end++
				}
				if end < len(rest) {
					if ev, ok := mapSeq(string(rest[:end+1])); ok {
						out = append(out, ev)
					}
					i += end + 1
					continue
				}
				// 不完整序列，丢弃
				i = len(data)
				continue
			}
			out = append(out, keyEvent{kind: keyEsc})
			i++
		case b == 0x03:
			out = append(out, keyEvent{kind: keyCtrlC})
			i++
		case b == '\r' || b == '\n':
			out = append(out, keyEvent{kind: keyEnter})
			i++
		case b == 0x7f || b == 0x08:
			out = append(out, keyEvent{kind: keyBackspace})
			i++
		case b >= 0x20:
			r, size := utf8.DecodeRune(data[i:])
			if r == utf8.RuneError && size <= 1 {
				i++
				continue
			}
			out = append(out, keyEvent{kind: keyRune, r: r})
			i += size
		default:
			i++
		}
	}
	return out
}
