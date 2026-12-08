package main

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const hdrGraphicsWhiteNits = 203.0

func pqSignal(nits float64) float64 {
	const (
		m1 = 2610.0 / 16384
		m2 = 2523.0 / 4096 * 128
		c1 = 3424.0 / 4096
		c2 = 2413.0 / 4096 * 32
		c3 = 2392.0 / 4096 * 32
	)
	y := math.Max(nits, 0) / 10000
	p := math.Pow(y, m1)
	return math.Pow((c1+c2*p)/(1+c3*p), m2)
}

func hlgSignal(scene float64) float64 {
	const (
		a = 0.17883277
		b = 0.28466892
		c = 0.55991073
	)
	scene = math.Max(scene, 0)
	if scene <= 1.0/12 {
		return math.Sqrt(3 * scene)
	}
	return a*math.Log(12*scene-b) + c
}

func sdrColorToHDR(r, g, b float64, transfer string) (float64, float64, float64) {
	lin := func(v float64) float64 { return math.Pow(math.Min(math.Max(v, 0), 1), 2.4) }
	lr, lg, lb := lin(r), lin(g), lin(b)
	wr := 0.627404*lr + 0.329283*lg + 0.043313*lb
	wg := 0.069097*lr + 0.919540*lg + 0.011362*lb
	wb := 0.016391*lr + 0.088013*lg + 0.895595*lb
	clamp := func(v float64) float64 { return math.Min(math.Max(v, 0), 1) }
	if transfer == "arib-std-b67" {
		const peak, gamma = 1000.0, 1.2
		dr, dg, db := wr*hdrGraphicsWhiteNits/peak, wg*hdrGraphicsWhiteNits/peak, wb*hdrGraphicsWhiteNits/peak
		yd := 0.2627*dr + 0.6780*dg + 0.0593*db
		k := 0.0
		if yd > 0 {
			k = math.Pow(yd, (1-gamma)/gamma)
		}
		return clamp(hlgSignal(dr * k)), clamp(hlgSignal(dg * k)), clamp(hlgSignal(db * k))
	}
	return clamp(pqSignal(wr * hdrGraphicsWhiteNits)), clamp(pqSignal(wg * hdrGraphicsWhiteNits)), clamp(pqSignal(wb * hdrGraphicsWhiteNits))
}

func sdrColor8ToHDR(r, g, b uint8, transfer string) (uint8, uint8, uint8) {
	fr, fg, fb := sdrColorToHDR(float64(r)/255, float64(g)/255, float64(b)/255, transfer)
	to8 := func(v float64) uint8 { return uint8(math.Round(v * 255)) }
	return to8(fr), to8(fg), to8(fb)
}

func hdrSubWhite(transfer string) (ass, hex string) {
	r, g, b := sdrColor8ToHDR(255, 255, 255, transfer)
	return fmt.Sprintf("&H00%02X%02X%02X", b, g, r), fmt.Sprintf("0x%02X%02X%02X", r, g, b)
}

var (
	reASSStyleColor    = regexp.MustCompile(`&H([0-9A-Fa-f]{6,8})`)
	reASSOverrideColor = regexp.MustCompile(`(\\[1-4]?c&H)([0-9A-Fa-f]{1,8})`)
	reASSMatrixLine    = regexp.MustCompile(`(?im)^[ \t]*YCbCr Matrix[ \t]*:.*$`)
	reASSScriptInfo    = regexp.MustCompile(`(?im)^\x{FEFF}?[ \t]*\[Script Info\][ \t]*\r?$`)
)

func remapASSColorHex(hex, transfer string) string {
	v, err := strconv.ParseUint(hex, 16, 32)
	if err != nil {
		return hex
	}
	alpha := v >> 24
	r, g, b := sdrColor8ToHDR(uint8(v), uint8(v>>8), uint8(v>>16), transfer)
	bgr := uint64(b)<<16 | uint64(g)<<8 | uint64(r)
	if len(hex) > 6 {
		return fmt.Sprintf("%0*X", len(hex), alpha<<24|bgr)
	}
	return fmt.Sprintf("%06X", bgr)
}

func remapASSColors(data []byte, transfer string) []byte {
	nl := []byte("\n")
	lines := bytes.Split(data, nl)
	for i, line := range lines {
		trimmed := bytes.TrimLeft(line, " \t\xef\xbb\xbf")
		switch {
		case bytes.HasPrefix(trimmed, []byte("Style:")):
			lines[i] = reASSStyleColor.ReplaceAllFunc(line, func(m []byte) []byte {
				return []byte("&H" + remapASSColorHex(string(m[2:]), transfer))
			})
		case bytes.HasPrefix(trimmed, []byte("Dialogue:")):
			lines[i] = reASSOverrideColor.ReplaceAllFunc(line, func(m []byte) []byte {
				sub := reASSOverrideColor.FindSubmatch(m)
				return append(append([]byte{}, sub[1]...), remapASSColorHex(string(sub[2]), transfer)...)
			})
		}
	}
	out := bytes.Join(lines, nl)
	matrix := []byte("YCbCr Matrix: None")
	if reASSMatrixLine.Match(out) {
		return reASSMatrixLine.ReplaceAll(out, matrix)
	}
	if loc := reASSScriptInfo.FindIndex(out); loc != nil {
		end := loc[1]
		insert := append([]byte("\n"), matrix...)
		return append(append(append([]byte{}, out[:end]...), insert...), out[end:]...)
	}
	return append(append([]byte("[Script Info]\n"), append(matrix, '\n')...), out...)
}

func prepareHDRSubtitle(subtitleFile, transfer string) (string, error) {
	dir := filepath.Dir(subtitleFile)
	ext := strings.ToLower(filepath.Ext(subtitleFile))
	stem := strings.TrimSuffix(filepath.Base(subtitleFile), filepath.Ext(subtitleFile))
	outPath := filepath.Join(dir, sanitizeTmpName(stem)+".muxer-hdr.ass")

	var data []byte
	var err error
	if ext == ".ass" || ext == ".ssa" {
		data, err = os.ReadFile(subtitleFile)
	} else {
		cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error", "-i", subtitleFile, "-f", "ass", outPath)
		hideWindow(cmd)
		if err = cmd.Run(); err == nil {
			data, err = os.ReadFile(outPath)
		}
	}
	if err != nil {
		os.Remove(outPath)
		return "", err
	}
	if !bytes.Contains(data, []byte("[Events]")) {
		os.Remove(outPath)
		return "", fmt.Errorf("字幕缺少 [Events]")
	}
	if err := os.WriteFile(outPath, remapASSColors(data, transfer), 0644); err != nil {
		os.Remove(outPath)
		return "", err
	}
	return outPath, nil
}

func hdrSubLUTPath(transfer string) string {
	if ok, _ := hasFilters("lut3d"); !ok {
		return ""
	}
	const size = 33
	name := "muxer-subhdr-pq.cube"
	if transfer == "arib-std-b67" {
		name = "muxer-subhdr-hlg.cube"
	}
	var sb strings.Builder
	sb.Grow(size * size * size * 28)
	fmt.Fprintf(&sb, "LUT_3D_SIZE %d\n", size)
	for bi := 0; bi < size; bi++ {
		for gi := 0; gi < size; gi++ {
			for ri := 0; ri < size; ri++ {
				r, g, b := sdrColorToHDR(float64(ri)/(size-1), float64(gi)/(size-1), float64(bi)/(size-1), transfer)
				fmt.Fprintf(&sb, "%.6f %.6f %.6f\n", r, g, b)
			}
		}
	}
	content := sb.String()
	path := filepath.Join(os.TempDir(), name)
	if st, err := os.Stat(path); err == nil && st.Size() == int64(len(content)) {
		return path
	}
	tmp := path + fmt.Sprintf(".%d.tmp", os.Getpid())
	if err := os.WriteFile(tmp, []byte(content), 0644); err != nil {
		return ""
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		if _, serr := os.Stat(path); serr != nil {
			return ""
		}
	}
	return path
}
