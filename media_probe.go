package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

var (
	probeCacheMu sync.Mutex
	probeCache   = map[string]any{}
)

const probeCacheLimit = 1024

func probeCacheKey(kind, path string) string {
	key := kind + "|" + strings.ToLower(filepath.Clean(path))
	if st, err := os.Stat(path); err == nil {
		key += fmt.Sprintf("|%d|%d", st.Size(), st.ModTime().UnixNano())
	}
	return key
}

func cachedProbe[T any](kind, path string, compute func() T) T {
	key := probeCacheKey(kind, path)

	probeCacheMu.Lock()
	if v, ok := probeCache[key]; ok {
		probeCacheMu.Unlock()
		return v.(T)
	}
	probeCacheMu.Unlock()

	val := compute()

	probeCacheMu.Lock()
	if len(probeCache) >= probeCacheLimit {
		probeCache = map[string]any{}
	}
	probeCache[key] = val
	probeCacheMu.Unlock()
	return val
}

type hdrMeta struct{ primaries, transfer, space string }

func hdrMetaOf(info *videoInfo, videoFile string) (primaries, transfer, space string) {
	if info != nil && info.ColorPrimaries != "" {
		return info.ColorPrimaries, info.ColorTransfer, info.ColorSpace
	}
	return detectHDRMeta(videoFile)
}

func detectHDRMeta(videoFile string) (primaries, transfer, space string) {
	m := cachedProbe("hdr", videoFile, func() hdrMeta {
		p, t, s := detectHDRMetaUncached(videoFile)
		return hdrMeta{p, t, s}
	})
	return m.primaries, m.transfer, m.space
}

func detectHDRMetaUncached(videoFile string) (primaries, transfer, space string) {
	cmd := exec.Command("ffprobe", "-v", "quiet",
		"-select_streams", "v:0",
		"-show_entries", "stream=color_primaries,color_transfer,color_space",
		"-of", "default=noprint_wrappers=1",
		videoFile)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return
	}
	for _, line := range strings.Split(decodeGBK(out), "\n") {
		kv := strings.SplitN(strings.TrimSpace(line), "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "color_primaries":
			primaries = kv[1]
		case "color_transfer":
			transfer = kv[1]
		case "color_space":
			space = kv[1]
		}
	}
	return
}

type streamSideData struct {
	isDV      bool
	hasHDRTag bool
	dvProfile int
	codecTag  string
}

func probeSideData(videoFile string) streamSideData {
	return cachedProbe("sidedata", videoFile, func() streamSideData {
		return probeSideDataUncached(videoFile)
	})
}

func probeSideDataUncached(videoFile string) streamSideData {
	cmd := exec.Command("ffprobe", "-v", "error",
		"-select_streams", "v:0",
		"-show_streams",
		"-show_frames",
		"-read_intervals", "%+#1",
		"-of", "json",
		videoFile)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return streamSideData{}
	}
	lower := strings.ToLower(string(out))
	var sd streamSideData
	if strings.Contains(lower, "dovi configuration record") ||
		strings.Contains(lower, "\"codec_tag_string\": \"dvh1\"") ||
		strings.Contains(lower, "\"codec_tag_string\": \"dvhe\"") ||
		strings.Contains(lower, "\"codec_tag_string\": \"dvav\"") ||
		strings.Contains(lower, "\"codec_tag_string\": \"dva1\"") {
		sd.isDV = true
	}
	if strings.Contains(lower, "mastering display metadata") ||
		strings.Contains(lower, "content light level metadata") {
		sd.hasHDRTag = true
	}
	var doc struct {
		Streams []struct {
			CodecTag string `json:"codec_tag_string"`
			SideData []struct {
				Type    string `json:"side_data_type"`
				Profile int    `json:"dv_profile"`
			} `json:"side_data_list"`
		} `json:"streams"`
		Frames []struct {
			SideData []struct {
				Type        string `json:"side_data_type"`
				RPUProfile  *int   `json:"vdr_rpu_profile"`
				BLFullRange int    `json:"bl_video_full_range_flag"`
			} `json:"side_data_list"`
		} `json:"frames"`
	}
	if json.Unmarshal(out, &doc) != nil {
		return sd
	}
	for _, st := range doc.Streams {
		sd.codecTag = strings.ToLower(st.CodecTag)
		for _, d := range st.SideData {
			if strings.Contains(strings.ToLower(d.Type), "dovi") {
				sd.isDV = true
				sd.dvProfile = d.Profile
			}
		}
	}
	for _, fr := range doc.Frames {
		for _, d := range fr.SideData {
			if d.RPUProfile == nil || !strings.Contains(d.Type, "Dolby Vision") {
				continue
			}
			sd.isDV = true
			if sd.dvProfile == 0 && *d.RPUProfile == 0 && d.BLFullRange == 1 {
				sd.dvProfile = 5
			}
		}
	}
	return sd
}

func dvCopyArgs(videoFile, outputPath string) []string {
	sd := probeSideData(videoFile)
	if !sd.isDV {
		return nil
	}
	switch strings.ToLower(filepath.Ext(outputPath)) {
	case ".mp4", ".m4v", ".mov":
		return []string{"-strict", "unofficial"}
	case ".mkv":
		plain := map[string]string{"dvh1": "hvc1", "dvhe": "hev1", "dva1": "avc1", "dvav": "avc3", "dav1": "av01"}
		if tag, ok := plain[sd.codecTag]; ok {
			return []string{"-tag:v:0", tag}
		}
	}
	return nil
}

func detectDolbyVision(videoFile string) bool {
	return probeSideData(videoFile).isDV
}

func isHDRTransfer(transfer string) bool {
	return transfer == "smpte2084" || transfer == "arib-std-b67"
}

func isHDRSource(info *videoInfo, videoFile string) bool {
	primaries, transfer, _ := hdrMetaOf(info, videoFile)
	if isHDRTransfer(transfer) {
		return true
	}
	if transfer != "" && transfer != "unknown" {
		return false
	}
	sd := probeSideData(videoFile)
	return sd.isDV || sd.hasHDRTag || primaries == "bt2020"
}

func colorTagFilter(primaries, transfer, space string) string {
	return "setparams=color_primaries=" + primaries + ":color_trc=" + transfer + ":colorspace=" + space
}

func hdrTagsOf(info *videoInfo, videoFile string) (primaries, transfer, space string) {
	primaries, transfer, space = hdrMetaOf(info, videoFile)
	if !isHDRTransfer(transfer) {
		transfer = "smpte2084"
	}
	if primaries == "" || primaries == "unknown" {
		primaries = "bt2020"
	}
	if space == "" || space == "unknown" {
		space = "bt2020nc"
	}
	return
}

type cropSample struct {
	w, h, x, y int
	ok         bool
}

func detectCrop(videoFile string, duration float64, srcW, srcH int) string {
	kind := fmt.Sprintf("crop|%dx%d", srcW, srcH)
	return cachedProbe(kind, videoFile, func() string {
		return detectCropUncached(videoFile, duration, srcW, srcH)
	})
}

func detectCropUncached(videoFile string, duration float64, srcW, srcH int) string {
	positions := []float64{0.10, 0.30, 0.50}
	if duration < 10 {
		positions = []float64{0.10}
	}

	samples := make([]cropSample, len(positions))
	var wg sync.WaitGroup
	for i, pos := range positions {
		wg.Add(1)
		go func(i int, pos float64) {
			defer wg.Done()
			samples[i] = cropDetectAt(videoFile, pos*duration)
		}(i, pos)
	}
	wg.Wait()

	best := cropSample{}
	for _, s := range samples {
		if s.ok && (!best.ok || s.w*s.h > best.w*best.h) {
			best = s
		}
	}
	if !best.ok {
		return ""
	}

	if srcW > 0 && srcH > 0 {
		origArea := srcW * srcH
		if float64(origArea-best.w*best.h)/float64(origArea) < 0.02 {
			return ""
		}
	}

	return fmt.Sprintf("crop=%d:%d:%d:%d", best.w, best.h, best.x, best.y)
}

func cropDetectAt(videoFile string, seekSec float64) cropSample {
	cmd := exec.Command("ffmpeg",
		"-ss", fmt.Sprintf("%.1f", seekSec),
		"-i", videoFile,
		"-vframes", "10",
		"-vf", "cropdetect=round=2",
		"-f", "null", "-")
	hideWindow(cmd)
	out, _ := cmd.CombinedOutput()

	lastCrop := ""
	for _, line := range strings.Split(string(out), "\n") {
		if i := strings.Index(line, "crop="); i >= 0 {
			lastCrop = line[i+5:]
		}
	}
	if lastCrop == "" {
		return cropSample{}
	}
	parts := strings.SplitN(lastCrop, ":", 4)
	if len(parts) != 4 {
		return cropSample{}
	}
	var s cropSample
	for i, dst := range []*int{&s.w, &s.h, &s.x, &s.y} {
		if _, err := fmt.Sscanf(strings.TrimSpace(parts[i]), "%d", dst); err != nil {
			return cropSample{}
		}
	}
	s.ok = true
	return s
}
