//go:build windows

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	_ "embed"
)

//go:embed studio.lua
var studioLua []byte

var (
	user32             = syscall.NewLazyDLL("user32.dll")
	procRegisterClass  = user32.NewProc("RegisterClassW")
	procCreateWindow   = user32.NewProc("CreateWindowExW")
	procDefWindowProc  = user32.NewProc("DefWindowProcW")
	procFindWindow     = user32.NewProc("FindWindowW")
	procClientToScreen = user32.NewProc("ClientToScreen")
	procSetWindowPos   = user32.NewProc("SetWindowPos")
	procShowWindow     = user32.NewProc("ShowWindow")
	procGetForeground  = user32.NewProc("GetForegroundWindow")
	procGetMessage     = user32.NewProc("GetMessageW")
	procTranslate      = user32.NewProc("TranslateMessage")
	procDispatch       = user32.NewProc("DispatchMessageW")
	studioHostCB       uintptr
	studioHost         uintptr
	studioHostOnce     sync.Once
	studioActivate     int32
)

type studioMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      screenPoint
}

type wndClassW struct {
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
}

type screenPoint struct {
	X int32
	Y int32
}

func studioHostProc(hwnd, msg, wp, lp uintptr) uintptr {
	if msg == 0x0021 && atomic.LoadInt32(&studioActivate) == 0 {
		return 3
	}
	if msg == 0x0100 && wp == 0x1B {
		go player.cmdSend("set_property", "fullscreen", false)
	}
	r, _, _ := procDefWindowProc.Call(hwnd, msg, wp, lp)
	return r
}

func studioHostThread(ready chan<- uintptr) {
	runtime.LockOSThread()
	studioHostCB = syscall.NewCallback(studioHostProc)
	hinst, _, _ := kernel32Job.NewProc("GetModuleHandleW").Call(0)
	name, _ := syscall.UTF16PtrFromString("MuxerStudioHost")
	cls := wndClassW{
		LpfnWndProc:   studioHostCB,
		HInstance:     hinst,
		HbrBackground: 4,
		LpszClassName: name,
	}
	procRegisterClass.Call(uintptr(unsafe.Pointer(&cls)))
	title, _ := syscall.UTF16PtrFromString("MuxerStudio")
	hwnd, _, _ := procCreateWindow.Call(
		0x08000080,
		uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(title)),
		0x80000000|0x02000000|0x04000000,
		0, 0, 640, 360,
		findMuxerWindow(),
		0,
		hinst,
		0,
	)
	ready <- hwnd
	if hwnd == 0 {
		return
	}
	var m studioMsg
	for {
		r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		procTranslate.Call(uintptr(unsafe.Pointer(&m)))
		procDispatch.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func ensureStudioHost() uintptr {
	studioHostOnce.Do(func() {
		ready := make(chan uintptr, 1)
		go studioHostThread(ready)
		studioHost = <-ready
	})
	return studioHost
}

func findMuxerWindow() uintptr {
	title, _ := syscall.UTF16PtrFromString("Muxer")
	hwnd, _, _ := procFindWindow.Call(0, uintptr(unsafe.Pointer(title)))
	return hwnd
}

func hideStudioHost() {
	if studioHost == 0 {
		return
	}
	procShowWindow.Call(studioHost, 0)
}

func placeStudioHost(x, y, w, h int) {
	host := ensureStudioHost()
	if host == 0 {
		return
	}
	owner := findMuxerWindow()
	pt := screenPoint{}
	if owner != 0 {
		procClientToScreen.Call(owner, uintptr(unsafe.Pointer(&pt)))
	}
	fg, _, _ := procGetForeground.Call()
	insert := owner
	flags := uintptr(0x0010 | 0x0040 | 0x0200)
	if fg == owner || fg == host {
		insert = 0
		flags = 0x0010 | 0x0040
	}
	procSetWindowPos.Call(
		host, insert,
		uintptr(int32(pt.X)+int32(x)),
		uintptr(int32(pt.Y)+int32(y)),
		uintptr(w), uintptr(h),
		flags,
	)
}

func findMPV() string {
	if p, err := exec.LookPath("mpv"); err == nil {
		return p
	}
	var dirs []string
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for i := 0; i < 4; i++ {
			dirs = append(dirs, dir)
			dir = filepath.Dir(dir)
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		dirs = append(dirs, cwd)
	}
	for _, dir := range dirs {
		for _, rel := range []string{
			filepath.Join("mpv", "mpv.exe"),
			"mpv.exe",
			filepath.Join("tools", "mpv", "mpv.exe"),
		} {
			p := filepath.Join(dir, rel)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
	}
	return ""
}

type studioPlayer struct {
	mu       sync.Mutex
	app      *App
	cmd      *exec.Cmd
	rw       *os.File
	cues     []StudioCue
	resX     int
	resY     int
	playW    int
	playH    int
	assPath  string
	subReady bool
	paused   bool
	full     bool
	watch    bool
	dur      float64
	lastTick time.Time
	pending  bool
	writeMu  sync.Mutex
}

var player studioPlayer

func (a *App) StudioOpen(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return "未选择视频"
	}
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return "视频文件不存在"
	}
	if err := player.ensure(a); err != nil {
		return "播放器启动失败: %s\n" + err.Error()
	}
	return ""
}

func (a *App) StudioLoad(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return "未选择视频"
	}
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return "视频文件不存在"
	}
	if err := player.ensure(a); err != nil {
		return "播放器启动失败: %s\n" + err.Error()
	}
	killStudioWorkers()
	player.mu.Lock()
	player.full = false
	player.mu.Unlock()
	player.cmdSend("loadfile", path, "replace")
	go a.studioWave(path)
	return ""
}

func (a *App) StudioCmd(action string, sec float64) {
	switch action {
	case "play":
		player.cmdSend("set_property", "pause", false)
	case "pause":
		player.cmdSend("set_property", "pause", true)
	case "toggle":
		player.cmdSend("cycle", "pause")
	case "seek":
		player.cmdSend("seek", sec, "absolute")
	case "fullscreen":
		player.mu.Lock()
		player.full = !player.full
		on := player.full
		watch := player.watch
		player.mu.Unlock()
		if on {
			atomic.StoreInt32(&studioActivate, 1)
		} else if !watch {
			atomic.StoreInt32(&studioActivate, 0)
		}
		player.cmdSend("set_property", "fullscreen", on)
	}
}

func (a *App) StudioSetCues(resX, resY int, cues []StudioCue) {
	player.mu.Lock()
	player.cues = append([]StudioCue(nil), cues...)
	if resX > 0 {
		player.resX = resX
	}
	if resY > 0 {
		player.resY = resY
	}
	player.scheduleSubsLocked()
	player.mu.Unlock()
}

func (a *App) StudioSetBounds(x, y, w, h int) {
	player.mu.Lock()
	full := player.full
	player.mu.Unlock()
	if full {
		return
	}
	if w < 20 || h < 20 {
		hideStudioHost()
		return
	}
	placeStudioHost(x, y, w, h)
}

func (a *App) StudioHide() {
	hideStudioHost()
}

func (a *App) StudioWatch(on bool) {
	player.mu.Lock()
	player.watch = on
	player.mu.Unlock()
	if on {
		atomic.StoreInt32(&studioActivate, 1)
		player.cmdSend("script-message", "muxer-mode", "watch")
		player.cmdSend("script-message-to", "osc", "osc-visibility", "auto", "no-osd")
		return
	}
	atomic.StoreInt32(&studioActivate, 0)
	player.cmdSend("set_property", "fullscreen", false)
	player.cmdSend("script-message", "muxer-mode", "edit")
	player.cmdSend("script-message-to", "osc", "osc-visibility", "never", "no-osd")
}

func (p *studioPlayer) ensure(a *App) error {
	p.mu.Lock()
	studioMu.Lock()
	alive := p.rw != nil && pidAlive(studioPlayerPID)
	studioMu.Unlock()
	p.app = a
	p.mu.Unlock()
	if alive {
		return nil
	}
	p.shutdown()
	mpv := findMPV()
	if mpv == "" {
		return fmt.Errorf("未找到播放器")
	}
	host := ensureStudioHost()
	if host == 0 {
		return fmt.Errorf("播放器窗口创建失败")
	}
	luaPath := filepath.Join(os.TempDir(), "muxer-studio.lua")
	if err := os.WriteFile(luaPath, studioLua, 0644); err != nil {
		return err
	}
	assPath := filepath.Join(os.TempDir(), "muxer-studio-view.ass")
	pipe := fmt.Sprintf(`\\.\pipe\muxer-studio-%d`, time.Now().UnixNano())
	args := []string{
		"--wid=" + strconv.FormatUint(uint64(host), 10),
		"--input-ipc-server=" + pipe,
		"--script=" + luaPath,
		"--idle=yes",
		"--keepaspect=yes",
		"--vo=gpu",
		"--gpu-context=d3d11",
		"--hwdec=auto-copy",
		"--script-opts=osc-visibility=never",
		"--osd-level=1",
		"--no-border",
		"--no-terminal",
		"--cursor-autohide=no",
	}
	cmd := exec.Command(mpv, args...)
	cmd.Dir = filepath.Dir(mpv)
	hideWindow(cmd)
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return err
	}
	noteStudioPlayer(cmd.Process.Pid)
	errBuf := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(io.LimitReader(stderr, 4096))
		io.Copy(io.Discard, stderr)
		errBuf <- strings.TrimSpace(string(b))
	}()
	var rw *os.File
	var openErr error
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rw, openErr = os.OpenFile(pipe, os.O_RDWR, 0)
		if openErr == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if openErr != nil {
		killStudioPlayer()
		tail := ""
		select {
		case tail = <-errBuf:
		default:
		}
		if tail == "" {
			tail = openErr.Error()
		}
		return fmt.Errorf("%s", tail)
	}
	p.mu.Lock()
	p.cmd = cmd
	p.rw = rw
	p.assPath = assPath
	p.subReady = false
	p.paused = true
	p.mu.Unlock()
	go p.readLoop()
	p.cmdSend("observe_property", 1, "time-pos")
	p.cmdSend("observe_property", 2, "duration")
	p.cmdSend("observe_property", 3, "pause")
	p.cmdSend("observe_property", 4, "width")
	p.cmdSend("observe_property", 5, "height")
	p.cmdSend("observe_property", 6, "fullscreen")
	return nil
}

func (p *studioPlayer) shutdown() {
	p.mu.Lock()
	rw := p.rw
	p.rw = nil
	p.cmd = nil
	p.mu.Unlock()
	if rw != nil {
		rw.Close()
	}
	killStudioPlayer()
}

func (p *studioPlayer) cmdSend(args ...any) {
	p.mu.Lock()
	rw := p.rw
	p.mu.Unlock()
	if rw == nil {
		return
	}
	b, err := json.Marshal(map[string]any{"command": args})
	if err != nil {
		return
	}
	b = append(b, '\n')
	p.writeMu.Lock()
	_, _ = rw.Write(b)
	p.writeMu.Unlock()
}

func (p *studioPlayer) readLoop() {
	p.mu.Lock()
	rw := p.rw
	p.mu.Unlock()
	if rw == nil {
		return
	}
	sc := bufio.NewScanner(rw)
	buf := make([]byte, 0, 64*1024)
	sc.Buffer(buf, 1024*1024)
	for sc.Scan() {
		var msg map[string]any
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		p.onMessage(msg)
	}
	p.mu.Lock()
	if p.rw == rw {
		p.rw = nil
	}
	p.mu.Unlock()
}

func (p *studioPlayer) onMessage(msg map[string]any) {
	ev, _ := msg["event"].(string)
	app := p.app
	switch ev {
	case "property-change":
		name, _ := msg["name"].(string)
		switch name {
		case "time-pos":
			t, ok := msg["data"].(float64)
			if !ok || app == nil {
				return
			}
			p.mu.Lock()
			paused := p.paused
			dur := p.dur
			now := time.Now()
			if now.Sub(p.lastTick) < 80*time.Millisecond {
				p.mu.Unlock()
				return
			}
			p.lastTick = now
			p.mu.Unlock()
			app.emit("studio:tick", map[string]any{"t": t, "dur": dur, "paused": paused})
		case "duration":
			if d, ok := msg["data"].(float64); ok && d > 0 {
				p.mu.Lock()
				p.dur = d
				paused := p.paused
				p.mu.Unlock()
				if app != nil {
					app.emit("studio:tick", map[string]any{"dur": d, "paused": paused})
				}
			}
		case "pause":
			paused, ok := msg["data"].(bool)
			if !ok || app == nil {
				return
			}
			p.mu.Lock()
			p.paused = paused
			dur := p.dur
			p.mu.Unlock()
			app.emit("studio:tick", map[string]any{"dur": dur, "paused": paused})
		case "width":
			if n, ok := msg["data"].(float64); ok && n > 0 {
				p.mu.Lock()
				p.playW = int(n)
				p.mu.Unlock()
			}
		case "height":
			if n, ok := msg["data"].(float64); ok && n > 0 {
				p.mu.Lock()
				p.playH = int(n)
				p.mu.Unlock()
			}
		case "fullscreen":
			on, ok := msg["data"].(bool)
			if !ok {
				return
			}
			p.mu.Lock()
			p.full = on
			watch := p.watch
			p.mu.Unlock()
			if on {
				atomic.StoreInt32(&studioActivate, 1)
			} else if !watch {
				atomic.StoreInt32(&studioActivate, 0)
			}
		}
	case "file-loaded":
		p.mu.Lock()
		p.subReady = false
		p.scheduleSubsLocked()
		p.mu.Unlock()
	case "client-message":
		raw, _ := msg["args"].([]any)
		if len(raw) < 7 || app == nil {
			return
		}
		vals := make([]string, len(raw))
		for i, v := range raw {
			vals[i], _ = v.(string)
		}
		if vals[0] != "muxer-mouse" {
			return
		}
		mx := atof(vals[2])
		my := atof(vals[3])
		ml := atof(vals[4])
		mt := atof(vals[5])
		vw := atof(vals[6])
		vh := 1.0
		if len(vals) > 7 {
			vh = atof(vals[7])
		}
		if vw < 1 {
			vw = 1
		}
		if vh < 1 {
			vh = 1
		}
		app.emit("studio:mouse", map[string]any{
			"kind": vals[1],
			"x":    (mx - ml) / vw,
			"y":    (my - mt) / vh,
		})
	}
}

func atof(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

func (p *studioPlayer) scheduleSubsLocked() {
	if p.pending || p.rw == nil {
		return
	}
	p.pending = true
	time.AfterFunc(50*time.Millisecond, p.flushSubs)
}

func (p *studioPlayer) flushSubs() {
	p.mu.Lock()
	p.pending = false
	cues := append([]StudioCue(nil), p.cues...)
	rx, ry := p.resX, p.resY
	path := p.assPath
	ready := p.subReady
	rw := p.rw
	p.mu.Unlock()
	if rw == nil || path == "" {
		return
	}
	if rx <= 0 {
		rx = 1920
	}
	if ry <= 0 {
		ry = 1080
	}
	os.WriteFile(path, []byte(studioASS(cues, rx, ry)), 0644)
	if !ready {
		p.cmdSend("sub-add", path, "select")
		p.mu.Lock()
		p.subReady = true
		p.mu.Unlock()
		return
	}
	p.cmdSend("sub-reload")
}

func studioASS(cues []StudioCue, rx, ry int) string {
	fs := ry / 22
	if fs < 18 {
		fs = 18
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Script Info]\nScriptType: v4.00+\nPlayResX: %d\nPlayResY: %d\nWrapStyle: 0\nScaledBorderAndShadow: yes\n\n", rx, ry)
	b.WriteString("[V4+ Styles]\n")
	b.WriteString("Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\n")
	fmt.Fprintf(&b, "Style: Default,Microsoft YaHei,%d,&H00FFFFFF,&H000000FF,&H00000000,&H64000000,0,0,0,0,100,100,0,0,1,1,1,2,20,20,40,1\n\n", fs)
	b.WriteString("[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n")
	for _, c := range cues {
		if !(c.End > c.Start) {
			continue
		}
		text := assText(c.Text)
		if c.X >= 0 && c.Y >= 0 {
			text = stripPos(text)
			x := int(c.X*float64(rx) + 0.5)
			y := int(c.Y*float64(ry) + 0.5)
			text = fmt.Sprintf(`{\an2\pos(%d,%d)}%s`, x, y, text)
		} else if !strings.Contains(text, `\an`) && !strings.Contains(text, `\pos`) {
			text = `{\an2}` + text
		}
		fmt.Fprintf(&b, "Dialogue: 0,%s,%s,Default,,0,0,0,,%s\n", assClock(c.Start), assClock(c.End), text)
	}
	return b.String()
}

func stripPos(s string) string {
	for {
		i := strings.Index(s, `\pos`)
		if i < 0 {
			return s
		}
		j := strings.Index(s[i:], ")")
		if j < 0 {
			return s
		}
		s = s[:i] + s[i+j+1:]
	}
}

func assClock(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	h := int(sec) / 3600
	m := (int(sec) % 3600) / 60
	s := int(sec) % 60
	cs := int((sec-float64(int(sec)))*100 + 0.5)
	if cs > 99 {
		cs = 99
	}
	return fmt.Sprintf("%d:%02d:%02d.%02d", h, m, s, cs)
}

func (a *App) studioWave(path string) {
	ctx, cancel := context.WithCancel(context.Background())
	studioMu.Lock()
	if studioCancel != nil {
		studioCancel()
	}
	studioCancel = cancel
	studioGen++
	gen := studioGen
	studioMu.Unlock()
	defer cancel()
	dur := studioProbeDuration(ctx, path)
	peaks := studioPeaks(ctx, path, dur)
	if !studioGenIs(gen) || a == nil {
		return
	}
	a.emit("studio:peaks", map[string]any{"peaks": peaks, "duration": dur})
}
