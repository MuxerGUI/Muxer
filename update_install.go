package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	updatePortableAsset  = "Muxer.exe"
	updateInstallerAsset = "Muxer-amd64-installer.exe"
	updateMinAssetSize   = 4 << 20
	updateDownloadBudget = 20 * time.Minute
)

var (
	updateDownloadBase = "https://github.com/"
	updateAPIBase      = "https://api.github.com/"
	updateInstalling   atomic.Bool
	reUpdateVersion    = regexp.MustCompile(`^\d+(\.\d+){1,3}$`)
)

type UpdateInstallResult struct {
	OK    bool   `json:"ok"`
	Mode  string `json:"mode"`
	Error string `json:"error"`
}

type updateAsset struct {
	url    string
	size   int64
	sha256 string
}

func updateAssetURL(repo, version, name string) string {
	return updateDownloadBase + repo + "/releases/download/v" + version + "/" + name
}

func fetchUpdateAsset(repo, version, name string) updateAsset {
	asset := updateAsset{url: updateAssetURL(repo, version, name)}
	ctx, cancel := context.WithTimeout(context.Background(), updateTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", updateAPIBase+"repos/"+repo+"/releases/tags/v"+version, nil)
	if err != nil {
		return asset
	}
	req.Header.Set("User-Agent", "Muxer/"+AppVersion)
	req.Header.Set("Accept", "application/vnd.github+json")
	client := newUpdateClient(true)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return asset
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return asset
	}
	var doc struct {
		Assets []struct {
			Name   string `json:"name"`
			Size   int64  `json:"size"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc) != nil {
		return asset
	}
	for _, it := range doc.Assets {
		if it.Name != name {
			continue
		}
		asset.size = it.Size
		if d := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(it.Digest)), "sha256:"); len(d) == 64 {
			asset.sha256 = d
		}
	}
	return asset
}

func downloadUpdateAsset(asset updateAsset, dest string, progress func(pct int)) error {
	ctx, cancel := context.WithTimeout(context.Background(), updateDownloadBudget)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", asset.url, nil)
	if err != nil {
		return fmt.Errorf("请求构造失败")
	}
	req.Header.Set("User-Agent", "Muxer/"+AppVersion)
	client := &http.Client{Transport: &http.Transport{
		Proxy:                 updateProxyFunc(),
		ResponseHeaderTimeout: 30 * time.Second,
	}}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return updateNetworkError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return fmt.Errorf("该版本没有 %s", filepath.Base(asset.url))
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("GitHub 返回 %d", resp.StatusCode)
	}
	total := asset.size
	if total <= 0 {
		total = resp.ContentLength
	}

	f, err := os.Create(dest)
	if err != nil {
		return fmt.Errorf("无法写入 %s: %v", dest, err)
	}
	hash := sha256.New()
	buf := make([]byte, 256<<10)
	var written int64
	lastPct := -1
	var head [2]byte
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if written < 2 {
				copy(head[written:], buf[:n])
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				os.Remove(dest)
				return fmt.Errorf("写入失败: %v", werr)
			}
			hash.Write(buf[:n])
			written += int64(n)
			if total > 0 && progress != nil {
				if pct := int(written * 100 / total); pct != lastPct {
					lastPct = pct
					progress(pct)
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			os.Remove(dest)
			return updateNetworkError(rerr)
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(dest)
		return fmt.Errorf("写入失败: %v", err)
	}

	fail := func(msg string) error {
		os.Remove(dest)
		return fmt.Errorf("%s", msg)
	}
	if asset.size > 0 && written != asset.size {
		return fail(fmt.Sprintf("下载不完整（%d / %d 字节）", written, asset.size))
	}
	if written < updateMinAssetSize || head != [2]byte{'M', 'Z'} {
		return fail("下载内容不是有效的程序文件")
	}
	if asset.sha256 != "" && hex.EncodeToString(hash.Sum(nil)) != asset.sha256 {
		return fail("校验和不一致")
	}
	return nil
}

func dirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".muxer-write-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}

func swapExecutable(exePath, newPath string) error {
	oldPath := exePath + ".old"
	os.Remove(oldPath)
	if err := os.Rename(exePath, oldPath); err != nil {
		return fmt.Errorf("无法替换程序文件: %v", err)
	}
	if err := os.Rename(newPath, exePath); err != nil {
		os.Rename(oldPath, exePath)
		return fmt.Errorf("无法替换程序文件: %v", err)
	}
	return nil
}

func cleanupOldExecutable() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	for i := 0; i < 10; i++ {
		if err := os.Remove(exe + ".old"); err == nil || os.IsNotExist(err) {
			break
		}
		time.Sleep(time.Second)
	}
	os.Remove(exe + ".new")
}

func (a *App) InstallUpdate(version string) UpdateInstallResult {
	fail := func(msg string) UpdateInstallResult { return UpdateInstallResult{Error: msg} }
	version = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(version), "v"), "V")
	if !reUpdateVersion.MatchString(version) || !versionNewer(version, AppVersion) {
		return fail("版本号无效")
	}
	if a.processing.Load() || a.queueRunning.Load() {
		return fail("有任务在执行")
	}
	if !updateInstalling.CompareAndSwap(false, true) {
		return fail("正在下载")
	}
	defer updateInstalling.Store(false)

	exe, err := os.Executable()
	if err != nil {
		return fail("无法定位程序文件: " + err.Error())
	}
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = resolved
	}
	repo := updateRepoID()
	progress := func(pct int) { a.emit("update:progress", map[string]interface{}{"pct": pct}) }

	portable := dirWritable(filepath.Dir(exe))
	assetName := updateInstallerAsset
	if portable {
		assetName = updatePortableAsset
	}
	asset := fetchUpdateAsset(repo, version, assetName)
	if asset.sha256 == "" {
		return fail("无法获取 Release 校验信息")
	}

	if portable {
		newPath := exe + ".new"
		if err := downloadUpdateAsset(asset, newPath, progress); err != nil {
			return fail(err.Error())
		}
		if a.processing.Load() || a.queueRunning.Load() {
			os.Remove(newPath)
			return fail("有任务在执行")
		}
		if err := swapExecutable(exe, newPath); err != nil {
			os.Remove(newPath)
			return fail(err.Error())
		}
		if err := exec.Command(exe).Start(); err != nil {
			return UpdateInstallResult{OK: true, Mode: "portable", Error: "已更新，重新启动失败: " + err.Error()}
		}
		a.quitSoon()
		return UpdateInstallResult{OK: true, Mode: "portable"}
	}

	installer := filepath.Join(os.TempDir(), fmt.Sprintf("Muxer-%s-installer.exe", version))
	if err := downloadUpdateAsset(asset, installer, progress); err != nil {
		return fail(err.Error())
	}
	if a.processing.Load() || a.queueRunning.Load() {
		os.Remove(installer)
		return fail("有任务在执行")
	}
	launch := exec.Command("cmd", "/c", "start", "", installer)
	hideWindow(launch)
	if err := launch.Start(); err != nil {
		return fail("安装包启动失败: " + err.Error())
	}
	a.quitSoon()
	return UpdateInstallResult{OK: true, Mode: "installer"}
}

func (a *App) quitSoon() {
	if a.ctx == nil {
		return
	}
	go func() {
		time.Sleep(600 * time.Millisecond)
		runtime.Quit(a.ctx)
	}()
}
