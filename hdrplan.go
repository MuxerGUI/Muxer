package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

type hdrPlan struct {
	source    bool
	toSDR     bool
	forcedSDR bool
	pass      bool
	dv        bool
	reshape   bool
	noReshape bool
	primaries string
	transfer  string
	space     string
}

func encoderKeepsHDR(encoder, codec string) bool {
	if codec != "h265" && codec != "av1" {
		return false
	}
	return encoder != "amf" && encoder != "qsv"
}

func hdrForcedSDRReason(encoder, codec string) string {
	switch {
	case encoder == "amf":
		return "AMF 仅 8-bit"
	case encoder == "qsv":
		return "QSV 仅 8-bit"
	case codec != "h265" && codec != "av1":
		return "H.264 不保留 HDR"
	}
	return ""
}

var (
	placeboOnce sync.Once
	placeboOK   bool
)

func libplaceboUsable() bool {
	placeboOnce.Do(func() {
		if ok, _ := hasFilters("libplacebo"); !ok {
			return
		}
		cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "color=black:s=64x64:d=0.04",
			"-vf", "libplacebo=format=yuv420p", "-f", "null", "-")
		hideWindow(cmd)
		placeboOK = cmd.Run() == nil
	})
	return placeboOK
}

func planHDR(info *videoInfo, videoFile, encoder, codec string, wantSDR bool) hdrPlan {
	var p hdrPlan
	p.source = isHDRSource(info, videoFile)
	if !p.source {
		return p
	}
	sd := probeSideData(videoFile)
	p.dv = sd.isDV
	if sd.dvProfile == 5 {
		if libplaceboUsable() {
			p.reshape = true
		} else {
			p.noReshape = true
		}
	}
	p.toSDR = wantSDR
	if !p.toSDR && !encoderKeepsHDR(encoder, codec) {
		p.toSDR = true
		p.forcedSDR = true
	}
	p.pass = !p.toSDR
	switch {
	case p.toSDR:
		p.primaries, p.transfer, p.space = "bt709", "bt709", "bt709"
	case p.reshape:
		p.primaries, p.transfer, p.space = "bt2020", "smpte2084", "bt2020nc"
	default:
		p.primaries, p.transfer, p.space = hdrTagsOf(info, videoFile)
	}
	return p
}

func (p hdrPlan) label() string {
	if p.dv {
		return "杜比视界"
	}
	return "HDR"
}

func (a *App) logHDRPlan(p hdrPlan, forcedReason string) {
	if !p.source {
		return
	}
	switch {
	case p.forcedSDR && forcedReason != "":
		a.logf("info", "%s → SDR（%s）", p.label(), forcedReason)
	case p.toSDR:
		a.logf("info", "%s → SDR", p.label())
	case p.reshape:
		a.logf("info", "%s → HDR10", p.label())
	default:
		a.logf("info", "%s → HDR 透传", p.label())
	}
	if p.noReshape {
		a.log("warn", "杜比视界 Profile 5：libplacebo 不可用，色彩无法还原")
	}
}

const stripHDRMetaFilter = "sidedata=mode=delete:type=MASTERING_DISPLAY_METADATA,sidedata=mode=delete:type=CONTENT_LIGHT_LEVEL"

func placeboChain(primaries, transfer, space, pixFmt string) string {
	return fmt.Sprintf("libplacebo=colorspace=%s:color_primaries=%s:color_trc=%s:range=tv:format=%s", space, primaries, transfer, pixFmt)
}

func (p hdrPlan) preFilter(info *videoInfo, videoFile string) string {
	switch {
	case !p.source:
		return ""
	case p.reshape && p.toSDR:
		return placeboChain("bt709", "bt709", "bt709", "yuv420p") + "," + stripHDRMetaFilter
	case p.reshape:
		return placeboChain(p.primaries, p.transfer, p.space, "yuv420p10le")
	case p.toSDR:
		return tonemapChain(hdrTagsOf(info, videoFile))
	}
	return ""
}

func (p hdrPlan) webFilter() string {
	if !p.pass {
		return ""
	}
	return tonemapChain(p.primaries, p.transfer, p.space)
}

func colorTagText(primaries, transfer, space string) string {
	parts := []string{primaries, transfer, space}
	for i, v := range parts {
		if strings.TrimSpace(v) == "" {
			parts[i] = "unknown"
		}
	}
	return strings.Join(parts, "/")
}

func outputColorMismatch(outputPath, primaries, transfer, space string) string {
	if primaries == "" {
		return ""
	}
	if _, err := os.Stat(outputPath); err != nil {
		return ""
	}
	want := colorTagText(primaries, transfer, space)
	got := colorTagText(detectHDRMetaUncached(outputPath))
	if strings.EqualFold(got, want) {
		return ""
	}
	return trfStatic("色彩标记 %s，应为 %s", got, want)
}

var reDecodeError = regexp.MustCompile(`(?i)error while decoding|corrupt decoded frame|concealing \d+ DC|undecodable NALU|Error constructing the frame RPS|Could not find ref with POC|invalid as first byte of an EBML number|exceeds containing master element|exceeds max length|Invalid NAL unit size|Error splitting the input into NAL units|Packet corrupt|corrupt input packet|decode_slice_header error|missing picture in access unit|Error submitting packet to decoder|Error parsing NAL unit`)

var reRepeatedMessage = regexp.MustCompile(`Last message repeated (\d+) times`)

type decodeErrorCounter struct {
	n        int64
	lastSeen bool
}

func (c *decodeErrorCounter) feed(line string) {
	if m := reRepeatedMessage.FindStringSubmatch(line); m != nil {
		if c.lastSeen {
			if k, err := strconv.ParseInt(m[1], 10, 64); err == nil {
				c.n += k
			}
		}
		return
	}
	c.lastSeen = reDecodeError.MatchString(line)
	if c.lastSeen {
		c.n++
	}
}
