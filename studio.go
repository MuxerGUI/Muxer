package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type StudioPreview struct {
	URL      string    `json:"url"`
	Duration float64   `json:"duration"`
	Peaks    []float32 `json:"peaks"`
	Error    string    `json:"error,omitempty"`
	Detail   string    `json:"detail,omitempty"`
}

type StudioCue struct {
	Start  float64 `json:"start"`
	End    float64 `json:"end"`
	Text   string  `json:"text"`
	Format string  `json:"format"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
}

var (
	studioMu      sync.Mutex
	studioCancel  context.CancelFunc
	studioGen     int
	studioFile    string
	studioOutTime = regexp.MustCompile(`^out_time=(\d+):(\d+):(\d+(?:\.\d+)?)`)
)

func cancelStudioPreview() {
	studioMu.Lock()
	cancel := studioCancel
	studioMu.Unlock()
	if cancel != nil {
		cancel()
	}
	killStudioWorkers()
}

func studioGenIs(gen int) bool {
	studioMu.Lock()
	defer studioMu.Unlock()
	return gen == studioGen
}

func studioMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p != "/studio-preview" && !strings.HasSuffix(p, "/studio-preview") {
			next.ServeHTTP(w, r)
			return
		}
		studioMu.Lock()
		path := studioFile
		studioMu.Unlock()
		if path == "" {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, "preview.mp4", st.ModTime(), f)
	})
}

func (a *App) PrepareStudioPreview(videoPath string) StudioPreview {
	videoPath = strings.TrimSpace(videoPath)
	if videoPath == "" {
		return StudioPreview{Error: "未选择视频"}
	}
	st, err := os.Stat(videoPath)
	if err != nil || st.IsDir() {
		return StudioPreview{Error: "视频文件不存在"}
	}

	cancelStudioPreview()
	ctx, cancel := context.WithCancel(context.Background())
	studioMu.Lock()
	studioCancel = cancel
	studioGen++
	gen := studioGen
	studioMu.Unlock()
	defer cancel()

	dur := studioProbeDuration(ctx, videoPath)
	id := time.Now().UnixNano()
	part := filepath.Join(os.TempDir(), fmt.Sprintf("muxer-studio-%d.part.mp4", id))
	final := filepath.Join(os.TempDir(), fmt.Sprintf("muxer-studio-%d.mp4", id))
	defer os.Remove(part)

	withAudio := studioProbeHasAudio(ctx, videoPath)
	msg, ok := studioTranscode(ctx, a, gen, videoPath, part, dur, withAudio)
	if !ok && withAudio && ctx.Err() == nil && studioGenIs(gen) {
		_ = os.Remove(part)
		msg, ok = studioTranscode(ctx, a, gen, videoPath, part, dur, false)
	}
	if ctx.Err() != nil || !studioGenIs(gen) {
		return StudioPreview{}
	}
	if !ok {
		if msg == "" {
			msg = "ffmpeg"
		}
		a.logf("error", "预览生成失败: %s", msg)
		return StudioPreview{Error: "预览生成失败: %s", Detail: msg}
	}
	if err := os.Rename(part, final); err != nil {
		if copyErr := studioCopyFile(part, final); copyErr != nil {
			a.logf("error", "预览生成失败: %s", copyErr.Error())
			return StudioPreview{Error: "预览生成失败: %s", Detail: copyErr.Error()}
		}
	}
	studioMu.Lock()
	if gen != studioGen {
		studioMu.Unlock()
		_ = os.Remove(final)
		return StudioPreview{}
	}
	old := studioFile
	studioFile = final
	studioMu.Unlock()
	if old != "" && old != final {
		go func(p string) {
			time.Sleep(3 * time.Second)
			_ = os.Remove(p)
		}(old)
	}
	outDur := studioProbeDuration(ctx, final)
	if outDur <= 0 {
		outDur = dur
	}
	peaks := studioPeaks(ctx, final, outDur)
	if !studioGenIs(gen) {
		return StudioPreview{}
	}
	a.emit("studio:preview", map[string]int{"pct": 100})
	return StudioPreview{URL: "/studio-preview", Duration: outDur, Peaks: peaks}
}

func studioTranscode(ctx context.Context, a *App, gen int, videoPath, part string, dur float64, withAudio bool) (string, bool) {
	args := []string{
		"-y", "-hide_banner", "-loglevel", "error",
		"-i", videoPath,
		"-map", "0:V:0",
	}
	if withAudio {
		args = append(args, "-map", "0:a:0", "-c:a", "aac", "-ac", "2", "-b:a", "128k")
	} else {
		args = append(args, "-an")
	}
	args = append(args,
		"-vf", "scale=-2:'trunc(min(720,ih)/2)*2'",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "26", "-pix_fmt", "yuv420p",
		"-movflags", "+faststart",
		"-progress", "pipe:1", "-nostats",
		part,
	)
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	hideWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err.Error(), false
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err.Error(), false
	}
	if err := cmd.Start(); err != nil {
		return err.Error(), false
	}
	noteStudioWorker(cmd)
	errCh := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(stderr)
		errCh <- string(b)
	}()
	sc := bufio.NewScanner(stdout)
	last := time.Time{}
	for sc.Scan() {
		m := studioOutTime.FindStringSubmatch(sc.Text())
		if m == nil || dur <= 0 || !studioGenIs(gen) {
			continue
		}
		h, _ := strconv.ParseFloat(m[1], 64)
		mi, _ := strconv.ParseFloat(m[2], 64)
		se, _ := strconv.ParseFloat(m[3], 64)
		pct := (h*3600 + mi*60 + se) / dur * 100
		if pct < 0 {
			pct = 0
		}
		if pct > 99 {
			pct = 99
		}
		if time.Since(last) < 200*time.Millisecond {
			continue
		}
		last = time.Now()
		a.emit("studio:preview", map[string]int{"pct": int(pct)})
	}
	waitErr := cmd.Wait()
	tail := <-errCh
	if ctx.Err() != nil || !studioGenIs(gen) {
		return "", false
	}
	if waitErr != nil || !studioFileNonEmpty(part) {
		msg := studioTail(tail)
		if msg == "" && waitErr != nil {
			msg = waitErr.Error()
		}
		return msg, false
	}
	return "", true
}

func studioProbeDuration(ctx context.Context, path string) float64 {
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "format=duration", "-of", "default=nw=1:nk=1", path)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if v < 0 {
		return 0
	}
	return v
}

func studioProbeHasAudio(ctx context.Context, path string) bool {
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "a:0", "-show_entries", "stream=index", "-of", "csv=p=0", path)
	hideWindow(cmd)
	out, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(out)) != ""
}

func studioPeaks(ctx context.Context, path string, dur float64) []float32 {
	if dur <= 0 {
		return nil
	}
	const buckets = 1600
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-i", path, "-vn", "-ac", "1", "-ar", "8000", "-f", "s16le", "pipe:1")
	hideWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil
	}
	if err := cmd.Start(); err != nil {
		return nil
	}
	noteStudioWorker(cmd)
	peaks := make([]float32, buckets)
	total := int(dur * 8000)
	if total < buckets {
		total = buckets
	}
	buf := make([]byte, 8192)
	var carry []byte
	sample := 0
	for {
		n, rerr := stdout.Read(buf)
		chunk := buf[:n]
		if len(carry) > 0 {
			merged := make([]byte, 0, len(carry)+len(chunk))
			merged = append(merged, carry...)
			merged = append(merged, chunk...)
			chunk = merged
			carry = carry[:0]
		}
		pairs := len(chunk) &^ 1
		for i := 0; i+1 < pairs; i += 2 {
			v := int16(binary.LittleEndian.Uint16(chunk[i : i+2]))
			a := float32(v)
			if a < 0 {
				a = -a
			}
			a /= 32768
			b := sample * buckets / total
			if b >= buckets {
				b = buckets - 1
			}
			if a > peaks[b] {
				peaks[b] = a
			}
			sample++
		}
		if pairs < len(chunk) {
			carry = append(carry[:0], chunk[pairs:]...)
		}
		if rerr != nil {
			break
		}
	}
	_ = cmd.Wait()
	if sample == 0 {
		return nil
	}
	return peaks
}

func studioFileNonEmpty(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Size() > 0
}

func studioCopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func studioTail(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if !utf8.ValidString(line) {
			line = strings.ToValidUTF8(line, "")
		}
		r := []rune(line)
		if len(r) > 180 {
			line = string(r[len(r)-180:])
		}
		return line
	}
	return ""
}
