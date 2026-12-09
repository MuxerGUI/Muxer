//go:build !windows

package main

import "os/exec"

func noteStudioWorker(cmd *exec.Cmd) {}

func killStudioWorkers() {}

func killStudioPlayer() {}

func (a *App) StudioOpen(path string) string {
	return "未找到播放器"
}

func (a *App) StudioCmd(action string, sec float64) {}

func (a *App) StudioSetCues(resX, resY int, cues []StudioCue) {}

func (a *App) StudioSetBounds(x, y, w, h int) {}

func (a *App) StudioHide() {}
